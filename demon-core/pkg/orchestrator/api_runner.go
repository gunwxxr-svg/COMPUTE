package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"demon-agent/pkg/pool"
)

func isAPIAgent(agent string) bool {
	return agent == "gemini" || agent == "custom"
}

func firstNonEmptyEnv(envMap map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(envMap[k]); v != "" {
			return v
		}
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func envSliceToMap(env []string) map[string]string {
	out := make(map[string]string, len(env))
	for _, line := range env {
		if k, v, ok := strings.Cut(line, "="); ok {
			out[k] = v
		}
	}
	return out
}

func (m *Manager) runAPIAttempt(
	ctx context.Context,
	rec *TaskRecord,
	agent, systemPrompt, prompt string,
	env []string,
	acc *pool.Account,
	model string,
) (int, string, error) {
	envMap := envSliceToMap(env)
	apiKind := ""
	baseURL := ""
	apiKey := ""
	if acc != nil {
		apiKind = strings.ToLower(strings.TrimSpace(acc.CustomAPIKind))
		baseURL = strings.TrimSpace(acc.BaseURL)
		if model == "" {
			model = strings.TrimSpace(acc.Model)
		}
	}
	if apiKind == "" {
		apiKind = strings.ToLower(strings.TrimSpace(envMap["DEMON_CUSTOM_API_KIND"]))
	}
	if baseURL == "" {
		baseURL = strings.TrimSpace(envMap["DEMON_CUSTOM_BASE_URL"])
	}
	if agent == "gemini" || apiKind == "gemini" {
		apiKey = firstNonEmptyEnv(envMap, "GEMINI_API_KEY", "GOOGLE_API_KEY", "API_KEY")
		if model == "" {
			model = "gemini-2.5-flash"
		}
		return m.callGeminiAPI(ctx, rec, baseURL, apiKey, model, systemPrompt, prompt)
	}

	if apiKind == "anthropic" {
		apiKey = firstNonEmptyEnv(envMap, "ANTHROPIC_API_KEY", "API_KEY")
		return m.callAnthropicAPI(ctx, rec, baseURL, apiKey, model, systemPrompt, prompt)
	}

	// OpenAI-compatible (OpenAI, DeepSeek API, OpenRouter, Groq, vLLM, etc.)
	apiKey = firstNonEmptyEnv(envMap, "API_KEY", "OPENAI_API_KEY", "DEEPSEEK_API_KEY", "OPENROUTER_API_KEY", "GROQ_API_KEY")
	return m.callOpenAICompatAPI(ctx, rec, baseURL, apiKey, model, systemPrompt, prompt)
}

func (m *Manager) callGeminiAPI(
	ctx context.Context,
	rec *TaskRecord,
	baseURL, apiKey, model, systemPrompt, prompt string,
) (int, string, error) {
	if apiKey == "" {
		return 1, "missing GEMINI_API_KEY in pool", fmt.Errorf("missing GEMINI_API_KEY")
	}
	if baseURL == "" {
		baseURL = "https://generativelanguage.googleapis.com/v1beta"
	}
	endpoint := fmt.Sprintf("%s/models/%s:generateContent?key=%s", strings.TrimRight(baseURL, "/"), model, apiKey)

	payload := map[string]any{
		"contents": []map[string]any{
			{
				"role": "user",
				"parts": []map[string]string{
					{"text": prompt},
				},
			},
		},
	}
	if strings.TrimSpace(systemPrompt) != "" {
		payload["systemInstruction"] = map[string]any{
			"parts": []map[string]string{
				{"text": systemPrompt},
			},
		}
	}

	status, body, err := postJSON(ctx, endpoint, payload, nil)
	if err != nil {
		msg := err.Error()
		rec.appendOutput(msg + "\n")
		return 1, msg, err
	}
	if status >= 400 {
		msg := fmt.Sprintf("Gemini HTTP %d: %s", status, strings.TrimSpace(string(body)))
		rec.appendOutput(msg + "\n")
		return status, msg, fmt.Errorf("gemini returned %d", status)
	}

	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		txt := string(body)
		rec.appendOutput(txt + "\n")
		return 0, txt, nil
	}
	var out strings.Builder
	for _, c := range parsed.Candidates {
		for _, p := range c.Content.Parts {
			if strings.TrimSpace(p.Text) != "" {
				if p.Thought {
					out.WriteString("[Thought]\n")
				}
				out.WriteString(p.Text)
				out.WriteString("\n")
			}
		}
	}
	final := strings.TrimSpace(out.String())
	if final == "" {
		final = "(empty Gemini response)"
	}
	rec.appendOutput(final + "\n")
	if m.Logs != nil {
		m.Logs.EmitChunk("agent:gemini", rec.ID, final+"\n")
	}
	return 0, final, nil
}

func (m *Manager) callOpenAICompatAPI(
	ctx context.Context,
	rec *TaskRecord,
	baseURL, apiKey, model, systemPrompt, prompt string,
) (int, string, error) {
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	if apiKey == "" {
		return 1, "missing API key in pool", fmt.Errorf("missing API key")
	}
	if model == "" {
		model = "gpt-4o-mini"
	}
	endpoint := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint += "/chat/completions"
	}
	msgs := []map[string]string{}
	if strings.TrimSpace(systemPrompt) != "" {
		msgs = append(msgs, map[string]string{"role": "system", "content": systemPrompt})
	}
	msgs = append(msgs, map[string]string{"role": "user", "content": prompt})

	headers := map[string]string{"Authorization": "Bearer " + apiKey}
	status, body, err := postJSON(ctx, endpoint, map[string]any{
		"model":    model,
		"messages": msgs,
	}, headers)
	if err != nil {
		msg := err.Error()
		rec.appendOutput(msg + "\n")
		return 1, msg, err
	}
	if status >= 400 {
		msg := fmt.Sprintf("API HTTP %d: %s", status, strings.TrimSpace(string(body)))
		rec.appendOutput(msg + "\n")
		return status, msg, fmt.Errorf("api returned %d", status)
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		txt := string(body)
		rec.appendOutput(txt + "\n")
		return 0, txt, nil
	}
	var out strings.Builder
	for _, c := range parsed.Choices {
		if rc := strings.TrimSpace(c.Message.ReasoningContent); rc != "" {
			out.WriteString("[Thought]\n" + rc + "\n\n")
		}
		if ct := strings.TrimSpace(c.Message.Content); ct != "" {
			out.WriteString(ct + "\n")
		}
	}
	final := strings.TrimSpace(out.String())
	if final == "" {
		final = "(empty response)"
	}
	rec.appendOutput(final + "\n")
	if m.Logs != nil {
		m.Logs.EmitChunk("agent:custom", rec.ID, final+"\n")
	}
	return 0, final, nil
}

func (m *Manager) callAnthropicAPI(
	ctx context.Context,
	rec *TaskRecord,
	baseURL, apiKey, model, systemPrompt, prompt string,
) (int, string, error) {
	if baseURL == "" {
		baseURL = "https://api.anthropic.com/v1"
	}
	if apiKey == "" {
		return 1, "missing ANTHROPIC_API_KEY in pool", fmt.Errorf("missing API key")
	}
	if model == "" {
		model = "claude-sonnet-4-5"
	}
	endpoint := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(endpoint, "/messages") {
		endpoint += "/messages"
	}
	bodyObj := map[string]any{
		"model":      model,
		"max_tokens": 4096,
		"messages": []map[string]string{
			{"role": "user", "content": prompt},
		},
	}
	if strings.TrimSpace(systemPrompt) != "" {
		bodyObj["system"] = systemPrompt
	}
	headers := map[string]string{
		"x-api-key":         apiKey,
		"anthropic-version": "2023-06-01",
	}
	status, body, err := postJSON(ctx, endpoint, bodyObj, headers)
	if err != nil {
		msg := err.Error()
		rec.appendOutput(msg + "\n")
		return 1, msg, err
	}
	if status >= 400 {
		msg := fmt.Sprintf("Anthropic HTTP %d: %s", status, strings.TrimSpace(string(body)))
		rec.appendOutput(msg + "\n")
		return status, msg, fmt.Errorf("anthropic returned %d", status)
	}
	var parsed struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		txt := string(body)
		rec.appendOutput(txt + "\n")
		return 0, txt, nil
	}
	var out strings.Builder
	for _, b := range parsed.Content {
		if strings.TrimSpace(b.Text) != "" {
			out.WriteString(b.Text + "\n")
		}
	}
	final := strings.TrimSpace(out.String())
	if final == "" {
		final = "(empty response)"
	}
	rec.appendOutput(final + "\n")
	return 0, final, nil
}

func postJSON(ctx context.Context, endpoint string, payload any, headers map[string]string) (int, []byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 3 * time.Minute}).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, data, err
}
