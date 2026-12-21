// Package orchestrator provides DEAMON's unified Main Agent & Subagent task runner,
// allowing X (or the Main Agent) to dispatch daily tasks or delegate sub-tasks across
// agy, claude, codex, opencode, dsh, and direct VM shell commands from one API.
package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"demon-agent/pkg/hub"
	"demon-agent/pkg/selfaware"

	"github.com/google/uuid"
)

// AgentInfo describes one agent backend available on the VM.
type AgentInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Role      string `json:"role"`
	Installed bool   `json:"installed"`
	Path      string `json:"path,omitempty"`
	SignedIn  bool   `json:"signed_in"`
	Detail    string `json:"detail,omitempty"`
}

// TaskRecord tracks a running or completed Main/Subagent task.
type TaskRecord struct {
	ID         string `json:"id"`
	Agent      string `json:"agent"`
	Prompt     string `json:"prompt"`
	Repo       string `json:"repo,omitempty"`
	Cwd        string `json:"cwd"`
	Status     string `json:"status"` // queued | running | done | error | aborted
	Output     string `json:"output"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	started    time.Time
	cancel     context.CancelFunc
	buf        bytes.Buffer
	mu         sync.Mutex
}

// Manager serves /api/demon/agents and /api/demon/tasks/.
type Manager struct {
	HomeDir      string
	WorkspaceDir string
	HubManager   *hub.HubManager
	SelfAware    *selfaware.Manager
	CustomBins   map[string]string
	Disabled     map[string]bool

	mu    sync.Mutex
	tasks map[string]*TaskRecord
	order []string
}

// NewManager creates an orchestrator manager.
func NewManager(homeDir, workspaceDir string, hubMgr *hub.HubManager, sa *selfaware.Manager, customBins map[string]string, disabled map[string]bool) *Manager {
	if customBins == nil {
		customBins = map[string]string{}
	}
	if disabled == nil {
		disabled = map[string]bool{}
	}
	return &Manager{
		HomeDir:      homeDir,
		WorkspaceDir: workspaceDir,
		HubManager:   hubMgr,
		SelfAware:    sa,
		CustomBins:   customBins,
		Disabled:     disabled,
		tasks:        map[string]*TaskRecord{},
	}
}

func (m *Manager) resolveBin(agent string) (string, bool) {
	if m.Disabled[agent] {
		return "", false
	}
	if c := strings.TrimSpace(m.CustomBins[agent]); c != "" {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c, true
		}
	}
	candidates := []string{
		filepath.Join(m.HomeDir, ".local", "bin", agent),
		filepath.Join(m.HomeDir, ".opencode", "bin", agent),
		filepath.Join(m.HomeDir, ".local", "share", "dsh", "node_modules", ".bin", agent),
	}
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c, true
		}
	}
	if p, err := exec.LookPath(agent); err == nil {
		return p, true
	}
	return "", false
}

func (m *Manager) hasAgyToken() bool {
	p := filepath.Join(m.HomeDir, ".gemini", "jetski-standalone-oauth-token")
	raw, err := os.ReadFile(p)
	return err == nil && len(strings.TrimSpace(string(raw))) > 10
}

// ListAgents returns status for Main Agent and every subagent backend.
func (m *Manager) ListAgents() []AgentInfo {
	agyPath, agyOK := m.resolveBin("agy")
	if !agyOK && m.HubManager != nil {
		if p := m.HubManager.GetAgyBin(); p != "" {
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				agyPath, agyOK = p, true
			}
		}
	}
	agyDetail := "CLI not installed"
	if agyOK {
		agyDetail = "Ready"
		if m.HubManager != nil {
			st, _, _, _ := m.HubManager.GetStatusInfo()
			agyDetail = "Hub: " + st
		}
	}

	claudePath, claudeOK := m.resolveBin("claude")
	codexPath, codexOK := m.resolveBin("codex")
	opencodePath, opencodeOK := m.resolveBin("opencode")
	dshPath, dshOK := m.resolveBin("dsh")

	bashPath, bashOK := exec.LookPath("bash")
	if !bashOK {
		bashPath, bashOK = exec.LookPath("sh")
	}

	return []AgentInfo{
		{ID: "main", Name: "DEAMON Main", Role: "Primary Orchestrator", Installed: agyOK || claudeOK || codexOK || opencodeOK || dshOK || bashOK, SignedIn: m.hasAgyToken() || claudeOK || codexOK || opencodeOK, Detail: "Auto-routes to best online agent with full VM + 20-repo context"},
		{ID: "agy", Name: "Antigravity (agy)", Role: "Subagent · Google", Installed: agyOK, Path: agyPath, SignedIn: m.hasAgyToken(), Detail: agyDetail},
		{ID: "claude", Name: "Claude Code", Role: "Subagent · Anthropic", Installed: claudeOK, Path: claudePath, SignedIn: fileExists(filepath.Join(m.HomeDir, ".claude.json")) || os.Getenv("ANTHROPIC_API_KEY") != "", Detail: statusText(claudeOK)},
		{ID: "codex", Name: "Codex", Role: "Subagent · OpenAI", Installed: codexOK, Path: codexPath, SignedIn: fileExists(filepath.Join(m.HomeDir, ".codex", "auth.json")) || os.Getenv("OPENAI_API_KEY") != "", Detail: statusText(codexOK)},
		{ID: "opencode", Name: "OpenCode", Role: "Subagent · Multi-Model", Installed: opencodeOK, Path: opencodePath, SignedIn: opencodeOK, Detail: statusText(opencodeOK)},
		{ID: "dsh", Name: "DeepSeek Harness", Role: "Subagent · DeepSeek", Installed: dshOK, Path: dshPath, SignedIn: dshOK, Detail: statusText(dshOK)},
		{ID: "shell", Name: "VM Shell (Direct)", Role: "Full Oracle VM Access", Installed: bashOK, Path: bashPath, SignedIn: true, Detail: "Direct bash command execution on VM-1"},
	}
}

func statusText(ok bool) string {
	if ok {
		return "Installed"
	}
	return "Not installed"
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

func (m *Manager) pickMainAgent() string {
	for _, cand := range []string{"agy", "claude", "codex", "opencode", "dsh"} {
		if _, ok := m.resolveBin(cand); ok {
			if cand == "agy" && !m.hasAgyToken() {
				continue
			}
			return cand
		}
	}
	for _, cand := range []string{"agy", "claude", "codex", "opencode", "dsh"} {
		if _, ok := m.resolveBin(cand); ok {
			return cand
		}
	}
	return "shell"
}

// StartTask launches an async task on Main Agent or a chosen Subagent.
func (m *Manager) StartTask(agent, prompt, cwd, repo string) (*TaskRecord, error) {
	agent = strings.ToLower(strings.TrimSpace(agent))
	if agent == "" || agent == "main" {
		agent = m.pickMainAgent()
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return nil, fmt.Errorf("prompt cannot be empty")
	}

	workDir := strings.TrimSpace(cwd)
	if workDir == "" && repo != "" {
		cand := filepath.Join(m.HomeDir, "projects", filepath.Base(repo))
		if fi, err := os.Stat(cand); err == nil && fi.IsDir() {
			workDir = cand
		}
	}
	if workDir == "" {
		workDir = m.WorkspaceDir
	}
	if workDir == "" {
		workDir = m.HomeDir
	}

	fullPrompt := prompt
	if agent != "shell" && m.SelfAware != nil {
		// Sync live architecture snapshot for subagents without bloating short prompts.
		_, _ = m.SelfAware.SyncFile()
		sysPath := filepath.Join(m.HomeDir, ".demon", "DEMON_SYSTEM.md")
		fullPrompt = fmt.Sprintf("[DEAMON Context File: %s | Target Repo: %s]\n\n%s", sysPath, repo, prompt)
	}

	cmd, err := m.buildCommand(agent, fullPrompt, prompt, workDir)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	execCmd := exec.CommandContext(ctx, cmd.Path, cmd.Args[1:]...)
	execCmd.Dir = workDir
	execCmd.Env = os.Environ()

	now := time.Now().UTC()
	rec := &TaskRecord{
		ID:        "task-" + uuid.NewString()[:8],
		Agent:     agent,
		Prompt:    prompt,
		Repo:      repo,
		Cwd:       workDir,
		Status:    "running",
		StartedAt: now.Format(time.RFC3339),
		started:   now,
		cancel:    cancel,
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		cancel()
		return nil, err
	}
	execCmd.Stdout = pw
	execCmd.Stderr = pw

	if err := execCmd.Start(); err != nil {
		pw.Close()
		pr.Close()
		cancel()
		return nil, err
	}
	pw.Close()

	m.mu.Lock()
	m.tasks[rec.ID] = rec
	m.order = append([]string{rec.ID}, m.order...)
	if len(m.order) > 50 {
		drop := m.order[50:]
		m.order = m.order[:50]
		for _, old := range drop {
			delete(m.tasks, old)
		}
	}
	m.mu.Unlock()

	go func() {
		defer pr.Close()
		defer cancel()
		tmp := make([]byte, 4096)
		for {
			n, rerr := pr.Read(tmp)
			if n > 0 {
				rec.mu.Lock()
				if rec.buf.Len() < 512*1024 {
					rec.buf.Write(tmp[:n])
				}
				rec.Output = rec.buf.String()
				rec.mu.Unlock()
			}
			if rerr != nil {
				break
			}
		}
		waitErr := execCmd.Wait()
		code := 0
		if execCmd.ProcessState != nil {
			code = execCmd.ProcessState.ExitCode()
		}
		fin := time.Now().UTC()
		rec.mu.Lock()
		rec.ExitCode = &code
		rec.FinishedAt = fin.Format(time.RFC3339)
		rec.DurationMs = fin.Sub(rec.started).Milliseconds()
		if rec.Status != "aborted" {
			if waitErr != nil {
				rec.Status = "error"
				if rec.Output == "" {
					rec.Output = waitErr.Error()
				}
			} else {
				rec.Status = "done"
			}
		}
		rec.mu.Unlock()
		m.persistTask(rec)
	}()

	return rec.snapshot(), nil
}

func (m *Manager) buildCommand(agent, fullPrompt, rawPrompt, workDir string) (*exec.Cmd, error) {
	switch agent {
	case "shell":
		sh := "/bin/bash"
		if _, err := os.Stat(sh); err != nil {
			sh = "/bin/sh"
		}
		return exec.Command(sh, "-lc", rawPrompt), nil
	case "agy":
		bin, ok := m.resolveBin("agy")
		if !ok {
			return nil, fmt.Errorf("agy binary not found on VM; install it first")
		}
		return exec.Command(bin, "-p", fullPrompt), nil
	case "claude":
		bin, ok := m.resolveBin("claude")
		if !ok {
			return nil, fmt.Errorf("claude binary not found on VM")
		}
		return exec.Command(bin, "-p", fullPrompt, "--dangerously-skip-permissions"), nil
	case "codex":
		bin, ok := m.resolveBin("codex")
		if !ok {
			return nil, fmt.Errorf("codex binary not found on VM")
		}
		return exec.Command(bin, "exec", "--full-auto", fullPrompt), nil
	case "opencode":
		bin, ok := m.resolveBin("opencode")
		if !ok {
			return nil, fmt.Errorf("opencode binary not found on VM")
		}
		return exec.Command(bin, "run", fullPrompt), nil
	case "dsh":
		bin, ok := m.resolveBin("dsh")
		if !ok {
			return nil, fmt.Errorf("dsh binary not found on VM")
		}
		return exec.Command(bin, "-p", fullPrompt), nil
	default:
		_ = workDir
		return nil, fmt.Errorf("unknown agent %q", agent)
	}
}

func (m *Manager) persistTask(rec *TaskRecord) {
	dir := filepath.Join(m.HomeDir, ".demon", "tasks")
	_ = os.MkdirAll(dir, 0o700)
	raw, err := json.MarshalIndent(rec.snapshot(), "", "  ")
	if err == nil {
		_ = os.WriteFile(filepath.Join(dir, rec.ID+".json"), raw, 0o600)
	}
}

func (r *TaskRecord) snapshot() *TaskRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *r
	cp.cancel = nil
	return &cp
}

// ListTasks returns recent tasks newest-first.
func (m *Manager) ListTasks() []*TaskRecord {
	m.mu.Lock()
	ids := append([]string(nil), m.order...)
	out := make([]*TaskRecord, 0, len(ids))
	for _, id := range ids {
		if r := m.tasks[id]; r != nil {
			out = append(out, r.snapshot())
		}
	}
	m.mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartedAt > out[j].StartedAt })
	return out
}

// Abort cancels a running task.
func (m *Manager) Abort(id string) bool {
	m.mu.Lock()
	r := m.tasks[strings.TrimSpace(id)]
	m.mu.Unlock()
	if r == nil {
		return false
	}
	r.mu.Lock()
	r.Status = "aborted"
	cancel := r.cancel
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return true
}

// ServeAgents handles GET /api/demon/agents.
func (m *Manager) ServeAgents(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"agents":  m.ListAgents(),
	})
}

// ServeTasks handles /api/demon/tasks/.
func (m *Manager) ServeTasks(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/demon/tasks"), "/")
	switch {
	case rest == "" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "tasks": m.ListTasks()})

	case rest == "" && r.Method == http.MethodPost:
		var req struct {
			Agent  string `json:"agent"`
			Prompt string `json:"prompt"`
			Cwd    string `json:"cwd"`
			Repo   string `json:"repo"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
			return
		}
		rec, err := m.StartTask(req.Agent, req.Prompt, req.Cwd, req.Repo)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "task": rec})

	case rest == "abort" && r.Method == http.MethodPost:
		var req struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req)
		writeJSON(w, http.StatusOK, map[string]any{"success": m.Abort(req.ID)})

	default:
		m.mu.Lock()
		rec := m.tasks[rest]
		m.mu.Unlock()
		if rec == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "task not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "task": rec.snapshot()})
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
