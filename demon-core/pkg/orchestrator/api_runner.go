package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"demon-agent/pkg/pool"
)

func isAPIAgent(agent string) bool {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "gemini", "custom", "openrouter", "groq", "openai", "anthropic", "deepseek", "xai", "mistral", "together", "cerebras", "nvidia", "fireworks":
		return true
	default:
		return false
	}
}

func shouldUseAPIRunner(agent string, acc *pool.Account, opts TaskOptions) bool {
	if isAPIAgent(agent) {
		return true
	}
	if strings.TrimSpace(opts.CustomBaseURL) != "" || strings.TrimSpace(opts.CustomAPIKind) != "" {
		return true
	}
	if acc == nil || strings.EqualFold(agent, "agy") {
		return false
	}
	if acc.Kind == "custom" || strings.TrimSpace(acc.BaseURL) != "" || strings.TrimSpace(acc.CustomAPIKind) != "" {
		return true
	}
	for _, k := range []string{"API_KEY", "OPENAI_API_KEY", "OPENROUTER_API_KEY", "GROQ_API_KEY", "DEEPSEEK_API_KEY", "ANTHROPIC_API_KEY", "GEMINI_API_KEY", "GOOGLE_API_KEY", "XAI_API_KEY"} {
		if strings.TrimSpace(acc.EnvVars[k]) != "" {
			return true
		}
	}
	return false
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

func shouldEnableShellTool(envMap map[string]string) bool {
	if strings.EqualFold(strings.TrimSpace(envMap["DEMON_AGENT_ROLE"]), "boss") {
		return true
	}
	allowed := strings.TrimSpace(envMap["DEMON_ALLOWED_TOOLS"])
	if allowed == "" {
		return true
	}
	for _, item := range strings.Split(allowed, ",") {
		switch strings.ToLower(strings.TrimSpace(item)) {
		case "shell", "github", "kaggle", "rclone":
			return true
		}
	}
	return false
}

func runScopedShell(ctx context.Context, workDir string, env []string, cmdStr string) string {
	cmdCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	sh := "/bin/bash"
	if _, err := os.Stat(sh); err != nil {
		sh = "/bin/sh"
	}
	c := exec.CommandContext(cmdCtx, sh, "-lc", cmdStr)
	if strings.TrimSpace(workDir) != "" {
		c.Dir = workDir
	}
	c.Env = env
	out, err := c.CombinedOutput()
	txt := strings.TrimSpace(string(out))
	if len(txt) > 16*1024 {
		txt = txt[:16*1024] + "\n...[truncated]"
	}
	if err != nil {
		if txt == "" {
			return "ERROR: " + err.Error()
		}
		return fmt.Sprintf("EXIT ERROR (%v):\n%s", err, txt)
	}
	if txt == "" {
		return "(exit 0, empty output)"
	}
	return txt
}

func formatThoughtAnswer(thoughts, answers []string) string {
	var b strings.Builder
	if t := strings.TrimSpace(strings.Join(thoughts, "\n")); t != "" {
		b.WriteString("[Thought]\n")
		b.WriteString(t)
		b.WriteString("\n\n")
	}
	if a := strings.TrimSpace(strings.Join(answers, "\n")); a != "" {
		b.WriteString(a)
	}
	return strings.TrimSpace(b.String())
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
	allowShell := shouldEnableShellTool(envMap)
	prov := strings.ToLower(strings.TrimSpace(agent))
	if prov == "gemini" || apiKind == "gemini" || (prov == "custom" && strings.HasPrefix(firstNonEmptyEnv(envMap, "GEMINI_API_KEY", "GOOGLE_API_KEY", "API_KEY"), "AIza") && baseURL == "") {
		apiKey = firstNonEmptyEnv(envMap, "GEMINI_API_KEY", "GOOGLE_API_KEY", "API_KEY")
		if model == "" {
			model = "gemini-2.5-flash"
		}
		return m.callGeminiAPI(ctx, rec, baseURL, apiKey, model, systemPrompt, prompt, env, allowShell)
	}

	if prov == "anthropic" || prov == "claude" || apiKind == "anthropic" || (prov == "custom" && strings.HasPrefix(firstNonEmptyEnv(envMap, "ANTHROPIC_API_KEY", "API_KEY"), "sk-ant-") && baseURL == "") {
		apiKey = firstNonEmptyEnv(envMap, "ANTHROPIC_API_KEY", "API_KEY")
		return m.callAnthropicAPI(ctx, rec, baseURL, apiKey, model, systemPrompt, prompt, env, allowShell)
	}

	apiKey = firstNonEmptyEnv(envMap, "API_KEY", "OPENROUTER_API_KEY", "GROQ_API_KEY", "OPENAI_API_KEY", "DEEPSEEK_API_KEY", "XAI_API_KEY", "GEMINI_API_KEY")
	if baseURL == "" {
		switch prov {
		case "openrouter":
			baseURL = "https://openrouter.ai/api/v1"
			if model == "" {
				model = "deepseek/deepseek-chat-v3-0324:free"
			}
		case "groq":
			baseURL = "https://api.groq.com/openai/v1"
			if model == "" {
				model = "llama-3.3-70b-versatile"
			}
		case "deepseek", "dsh":
			baseURL = "https://api.deepseek.com"
			if model == "" {
				model = "deepseek-chat"
			}
		case "xai":
			baseURL = "https://api.x.ai/v1"
			if model == "" {
				model = "grok-3-mini"
			}
		case "mistral":
			baseURL = "https://api.mistral.ai/v1"
			if model == "" {
				model = "mistral-small-latest"
			}
		case "together":
			baseURL = "https://api.together.xyz/v1"
		case "cerebras":
			baseURL = "https://api.cerebras.ai/v1"
		case "nvidia":
			baseURL = "https://integrate.api.nvidia.com/v1"
		case "fireworks":
			baseURL = "https://api.fireworks.ai/inference/v1"
		case "openai", "codex":
			baseURL = "https://api.openai.com/v1"
			if model == "" {
				model = "gpt-4o-mini"
			}
		default:
			switch {
			case strings.HasPrefix(apiKey, "sk-or-"):
				baseURL = "https://openrouter.ai/api/v1"
			case strings.HasPrefix(apiKey, "gsk_"):
				baseURL = "https://api.groq.com/openai/v1"
			case strings.HasPrefix(apiKey, "xai-"):
				baseURL = "https://api.x.ai/v1"
			}
		}
	}
	return m.callOpenAICompatAPI(ctx, rec, baseURL, apiKey, model, systemPrompt, prompt, env, allowShell)
}

func (m *Manager) callGeminiAPI(
	ctx context.Context,
	rec *TaskRecord,
	baseURL, apiKey, model, systemPrompt, prompt string,
	env []string,
	allowShell bool,
) (int, string, error) {
	if apiKey == "" {
		return 1, "missing GEMINI_API_KEY in pool", fmt.Errorf("missing GEMINI_API_KEY")
	}
	if baseURL == "" {
		baseURL = "https://generativelanguage.googleapis.com/v1beta"
	}
	endpoint := fmt.Sprintf("%s/models/%s:generateContent?key=%s", strings.TrimRight(baseURL, "/"), model, apiKey)

	contents := []map[string]any{
		{
			"role":  "user",
			"parts": []map[string]any{{"text": prompt}},
		},
	}
	toolsDecl := []map[string]any{
		{
			"functionDeclarations": []map[string]any{
				{
					"name":        "run_command",
					"description": "Execute bash/shell commands on DEAMON VM including $DEMON_BIN --ctl, git, kaggle, and rclone.",
					"parameters": map[string]any{
						"type": "OBJECT",
						"properties": map[string]any{
							"command": map[string]any{"type": "STRING", "description": "Shell command to run"},
						},
						"required": []string{"command"},
					},
				},
			},
		},
	}

	var thoughts []string
	var answers []string
	includeTools := allowShell
	for turn := 0; turn < 6; turn++ {
		payload := map[string]any{"contents": contents}
		if strings.TrimSpace(systemPrompt) != "" {
			payload["systemInstruction"] = map[string]any{
				"parts": []map[string]string{{"text": systemPrompt}},
			}
		}
		if includeTools {
			payload["tools"] = toolsDecl
		}
		status, body, err := postJSON(ctx, endpoint, payload, nil)
		if err != nil {
			msg := err.Error()
			rec.appendOutput(msg + "\n")
			return 1, msg, err
		}
		if status == 400 && includeTools && strings.Contains(strings.ToLower(string(body)), "tool") {
			includeTools = false
			turn--
			continue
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
						Text         string `json:"text"`
						Thought      bool   `json:"thought"`
						FunctionCall *struct {
							Name string         `json:"name"`
							Args map[string]any `json:"args"`
						} `json:"functionCall"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			txt := string(body)
			rec.appendOutput(txt + "\n")
			return 0, txt, nil
		}

		var modelParts []map[string]any
		var funcResps []map[string]any
		for _, c := range parsed.Candidates {
			for _, p := range c.Content.Parts {
				if p.FunctionCall != nil && strings.EqualFold(p.FunctionCall.Name, "run_command") {
					cmdStr, _ := p.FunctionCall.Args["command"].(string)
					if strings.TrimSpace(cmdStr) != "" {
						if rec.ProfileID != "" {
							stepCmd := strings.TrimSpace(cmdStr)
							if len(stepCmd) > 72 {
								stepCmd = stepCmd[:72] + "..."
							}
							m.SetProfileLiveStep(rec.ProfileID, "$ "+stepCmd)
						}
						rec.appendOutput(fmt.Sprintf("[Tool: run_command] $ %s\n", cmdStr))
						res := runScopedShell(ctx, rec.Cwd, env, cmdStr)
						rec.appendOutput(res + "\n")
						if rec.ProfileID != "" {
							m.SetProfileLiveStep(rec.ProfileID, "Thinking...")
						}
						modelParts = append(modelParts, map[string]any{
							"functionCall": map[string]any{
								"name": p.FunctionCall.Name,
								"args": p.FunctionCall.Args,
							},
						})
						funcResps = append(funcResps, map[string]any{
							"functionResponse": map[string]any{
								"name":     p.FunctionCall.Name,
								"response": map[string]any{"output": res},
							},
						})
					}
					continue
				}
				if strings.TrimSpace(p.Text) != "" {
					modelParts = append(modelParts, map[string]any{"text": p.Text})
					if p.Thought {
						thoughts = append(thoughts, strings.TrimSpace(p.Text))
					} else {
						answers = append(answers, strings.TrimSpace(p.Text))
					}
				}
			}
		}
		if len(funcResps) > 0 && includeTools {
			contents = append(contents,
				map[string]any{"role": "model", "parts": modelParts},
				map[string]any{"role": "user", "parts": funcResps},
			)
			continue
		}
		break
	}

	final := formatThoughtAnswer(thoughts, answers)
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
	env []string,
	allowShell bool,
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
	msgs := []map[string]any{}
	if strings.TrimSpace(systemPrompt) != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": systemPrompt})
	}
	msgs = append(msgs, map[string]any{"role": "user", "content": prompt})

	headers := map[string]string{"Authorization": "Bearer " + apiKey}
	tools := []map[string]any{
		{
			"type": "function",
			"function": map[string]any{
				"name":        "run_command",
				"description": "Execute bash/shell commands on DEAMON VM including $DEMON_BIN --ctl, git, kaggle, and rclone.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"command": map[string]any{"type": "string", "description": "Shell command to execute"},
					},
					"required": []string{"command"},
				},
			},
		},
	}

	var thoughts []string
	var answers []string
	includeTools := allowShell
	for turn := 0; turn < 6; turn++ {
		payload := map[string]any{
			"model":    model,
			"messages": msgs,
		}
		if includeTools {
			payload["tools"] = tools
		}
		status, body, err := postJSON(ctx, endpoint, payload, headers)
		if err != nil {
			msg := err.Error()
			rec.appendOutput(msg + "\n")
			return 1, msg, err
		}
		if status == 400 && includeTools && strings.Contains(strings.ToLower(string(body)), "tool") {
			includeTools = false
			turn--
			continue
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
					ToolCalls        []struct {
						ID       string `json:"id"`
						Type     string `json:"type"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			txt := string(body)
			rec.appendOutput(txt + "\n")
			return 0, txt, nil
		}

		executedTool := false
		for _, c := range parsed.Choices {
			if rc := strings.TrimSpace(c.Message.ReasoningContent); rc != "" {
				thoughts = append(thoughts, rc)
			}
			if ct := strings.TrimSpace(c.Message.Content); ct != "" {
				answers = append(answers, ct)
			}
			if len(c.Message.ToolCalls) > 0 && includeTools {
				msgs = append(msgs, map[string]any{
					"role":       "assistant",
					"content":    c.Message.Content,
					"tool_calls": c.Message.ToolCalls,
				})
				for _, tc := range c.Message.ToolCalls {
					var argObj struct {
						Command string `json:"command"`
					}
					_ = json.Unmarshal([]byte(tc.Function.Arguments), &argObj)
					cmdStr := strings.TrimSpace(argObj.Command)
					res := "unsupported tool"
					if strings.EqualFold(tc.Function.Name, "run_command") && cmdStr != "" {
						if rec.ProfileID != "" {
							stepCmd := cmdStr
							if len(stepCmd) > 72 {
								stepCmd = stepCmd[:72] + "..."
							}
							m.SetProfileLiveStep(rec.ProfileID, "$ "+stepCmd)
						}
						rec.appendOutput(fmt.Sprintf("[Tool: run_command] $ %s\n", cmdStr))
						res = runScopedShell(ctx, rec.Cwd, env, cmdStr)
						rec.appendOutput(res + "\n")
						if rec.ProfileID != "" {
							m.SetProfileLiveStep(rec.ProfileID, "Thinking...")
						}
					}
					msgs = append(msgs, map[string]any{
						"role":         "tool",
						"tool_call_id": tc.ID,
						"content":      res,
					})
					executedTool = true
				}
			}
		}
		if executedTool {
			continue
		}
		break
	}

	final := formatThoughtAnswer(thoughts, answers)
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
	env []string,
	allowShell bool,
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
	headers := map[string]string{
		"x-api-key":         apiKey,
		"anthropic-version": "2023-06-01",
	}
	msgs := []map[string]any{
		{"role": "user", "content": prompt},
	}
	tools := []map[string]any{
		{
			"name":        "run_command",
			"description": "Execute bash/shell commands on DEAMON VM including $DEMON_BIN --ctl, git, kaggle, and rclone.",
			"input_schema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{"type": "string", "description": "Shell command to execute"},
				},
				"required": []string{"command"},
			},
		},
	}

	var thoughts []string
	var answers []string
	includeTools := allowShell
	for turn := 0; turn < 6; turn++ {
		bodyObj := map[string]any{
			"model":      model,
			"max_tokens": 4096,
			"messages":   msgs,
		}
		if strings.TrimSpace(systemPrompt) != "" {
			bodyObj["system"] = systemPrompt
		}
		if includeTools {
			bodyObj["tools"] = tools
		}
		status, body, err := postJSON(ctx, endpoint, bodyObj, headers)
		if err != nil {
			msg := err.Error()
			rec.appendOutput(msg + "\n")
			return 1, msg, err
		}
		if status == 400 && includeTools && strings.Contains(strings.ToLower(string(body)), "tool") {
			includeTools = false
			turn--
			continue
		}
		if status >= 400 {
			msg := fmt.Sprintf("Anthropic HTTP %d: %s", status, strings.TrimSpace(string(body)))
			rec.appendOutput(msg + "\n")
			return status, msg, fmt.Errorf("anthropic returned %d", status)
		}
		var parsed struct {
			Content []struct {
				Type     string         `json:"type"`
				ID       string         `json:"id,omitempty"`
				Name     string         `json:"name,omitempty"`
				Text     string         `json:"text,omitempty"`
				Thinking string         `json:"thinking,omitempty"`
				Input    map[string]any `json:"input,omitempty"`
			} `json:"content"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			txt := string(body)
			rec.appendOutput(txt + "\n")
			return 0, txt, nil
		}

		var toolResults []map[string]any
		assistantBlocks := make([]map[string]any, 0, len(parsed.Content))
		for _, b := range parsed.Content {
			if b.Type == "thinking" && strings.TrimSpace(b.Thinking) != "" {
				thoughts = append(thoughts, strings.TrimSpace(b.Thinking))
			}
			if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
				answers = append(answers, strings.TrimSpace(b.Text))
				assistantBlocks = append(assistantBlocks, map[string]any{"type": "text", "text": b.Text})
			}
			if b.Type == "tool_use" && includeTools {
				assistantBlocks = append(assistantBlocks, map[string]any{
					"type":  "tool_use",
					"id":    b.ID,
					"name":  b.Name,
					"input": b.Input,
				})
				res := "unsupported tool"
				if strings.EqualFold(b.Name, "run_command") {
					cmdStr, _ := b.Input["command"].(string)
					cmdStr = strings.TrimSpace(cmdStr)
					if cmdStr != "" {
						if rec.ProfileID != "" {
							stepCmd := cmdStr
							if len(stepCmd) > 72 {
								stepCmd = stepCmd[:72] + "..."
							}
							m.SetProfileLiveStep(rec.ProfileID, "$ "+stepCmd)
						}
						rec.appendOutput(fmt.Sprintf("[Tool: run_command] $ %s\n", cmdStr))
						res = runScopedShell(ctx, rec.Cwd, env, cmdStr)
						rec.appendOutput(res + "\n")
						if rec.ProfileID != "" {
							m.SetProfileLiveStep(rec.ProfileID, "Thinking...")
						}
					}
				}
				toolResults = append(toolResults, map[string]any{
					"type":        "tool_result",
					"tool_use_id": b.ID,
					"content":     res,
				})
			}
		}
		if len(toolResults) > 0 && includeTools {
			msgs = append(msgs,
				map[string]any{"role": "assistant", "content": assistantBlocks},
				map[string]any{"role": "user", "content": toolResults},
			)
			continue
		}
		break
	}
	final := formatThoughtAnswer(thoughts, answers)
	if final == "" {
		final = "(empty response)"
	}
	rec.appendOutput(final + "\n")
	if m.Logs != nil {
		m.Logs.EmitChunk("agent:anthropic", rec.ID, final+"\n")
	}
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
