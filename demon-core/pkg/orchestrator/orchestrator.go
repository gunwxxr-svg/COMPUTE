// Package orchestrator provides DEAMON's unified Super-Agent Boss & Parallel Subagent
// task runner, integrating multi-account quota failover, isolated sandboxes, persistence,
// live log streaming, and 24/7 autonomous scheduling.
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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"demon-agent/pkg/hub"
	"demon-agent/pkg/logs"
	"demon-agent/pkg/opencode"
	"demon-agent/pkg/pool"
	"demon-agent/pkg/selfaware"

	"github.com/google/uuid"
)

// AgentInfo describes one agent backend and its pooled quota readiness.
type AgentInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Role      string `json:"role"`
	Tier      string `json:"tier,omitempty"` // boss | worker | system
	Installed bool   `json:"installed"`
	Path      string `json:"path,omitempty"`
	SignedIn  bool   `json:"signed_in"`
	IsBoss    bool   `json:"is_boss,omitempty"`
	IsWorker  bool   `json:"is_worker,omitempty"`
	PoolReady int    `json:"pool_ready,omitempty"`
	PoolTotal int    `json:"pool_total,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// TaskOptions configures single or subagent task execution.
type TaskOptions struct {
	Agent         string   `json:"agent"`
	Prompt        string   `json:"prompt"`
	Cwd           string   `json:"cwd,omitempty"`
	Repo          string   `json:"repo,omitempty"`
	AccountID     string   `json:"account_id,omitempty"`
	Model         string   `json:"model,omitempty"`
	ParentTaskID  string   `json:"parent_task_id,omitempty"`
	NoFailover    bool     `json:"no_failover,omitempty"`
	IsBoss        bool     `json:"is_boss,omitempty"`
	ProfileID     string   `json:"profile_id,omitempty"`
	MindMarkdown  string   `json:"mind_markdown,omitempty"`
	AllowedTools  []string `json:"allowed_tools,omitempty"`
	AllowedRepos  []string `json:"allowed_repos,omitempty"`
	KaggleKernels []string `json:"kaggle_kernels,omitempty"`
	CustomTools   []string `json:"custom_tools,omitempty"`
	CustomBaseURL string   `json:"custom_base_url,omitempty"`
	CustomAPIKind string   `json:"custom_api_kind,omitempty"`
}

// TaskRecord tracks a queued, running, or completed Boss/Subagent task.
type TaskRecord struct {
	ID            string   `json:"id"`
	Agent         string   `json:"agent"`
	ProfileID     string   `json:"profile_id,omitempty"`
	Role          string   `json:"role,omitempty"` // boss | subagent
	Prompt        string   `json:"prompt"`
	Repo          string   `json:"repo,omitempty"`
	Cwd           string   `json:"cwd"`
	Status        string   `json:"status"` // queued | running | done | error | aborted | interrupted
	AccountID     string   `json:"account_id,omitempty"`
	AccountLabel  string   `json:"account_label,omitempty"`
	Model         string   `json:"model,omitempty"`
	ParentTaskID  string   `json:"parent_task_id,omitempty"`
	Failovers     int      `json:"failovers,omitempty"`
	TriedAccounts []string `json:"tried_accounts,omitempty"`
	Output        string   `json:"output"`
	ExitCode      *int     `json:"exit_code,omitempty"`
	StartedAt     string   `json:"started_at"`
	FinishedAt    string   `json:"finished_at,omitempty"`
	DurationMs    int64    `json:"duration_ms,omitempty"`
	started       time.Time
	cancel        context.CancelFunc
	buf           bytes.Buffer
	mu            sync.Mutex
}

// Manager serves /api/demon/agents, /api/demon/boss, /api/demon/schedules, /api/demon/agent-profiles, and /api/demon/tasks/.
type Manager struct {
	HomeDir      string
	WorkspaceDir string
	HubManager   *hub.HubManager
	OpenCodeMgr  *opencode.Manager
	SelfAware    *selfaware.Manager
	Pool         *pool.Manager
	Logs         *logs.Hub
	Port         string
	SecToken     string
	BinPath      string
	CustomBins   map[string]string
	Disabled     map[string]bool

	mu                  sync.Mutex
	profileMu           sync.Mutex
	bossCfg             BossConfig
	tasks               map[string]*TaskRecord
	order               []string
	schedMu             sync.Mutex
	reportMu            sync.Mutex
	activeMu            sync.Mutex
	activeHeavy         int
	bossLoopMu          sync.Mutex
	lastBossCheckAt     time.Time
	lastBossWakeAt      time.Time
	lastSubagentEventAt time.Time
	bossConsecFails     atomic.Int32
	bossNextWakeUnix    atomic.Int64
	ocModelsMu          sync.Mutex
	ocModelsCache       []string
	ocModelsAt          time.Time
	liveSteps           map[string]string
	nowFn               func() time.Time
}

// NewManager creates an orchestrator manager and restores saved task history.
func NewManager(homeDir, workspaceDir string, hubMgr *hub.HubManager, sa *selfaware.Manager, customBins map[string]string, disabled map[string]bool) *Manager {
	if customBins == nil {
		customBins = map[string]string{}
	}
	if disabled == nil {
		disabled = map[string]bool{}
	}
	exe, _ := os.Executable()
	m := &Manager{
		HomeDir:      homeDir,
		WorkspaceDir: workspaceDir,
		HubManager:   hubMgr,
		SelfAware:    sa,
		BinPath:      exe,
		CustomBins:   customBins,
		Disabled:     disabled,
		tasks:        map[string]*TaskRecord{},
		liveSteps:    map[string]string{},
		nowFn:        time.Now,
	}
	m.bossCfg = m.loadBossLocked()
	m.restoreSavedTasks()
	return m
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
		filepath.Join(m.HomeDir, ".bun", "bin", agent),
		filepath.Join(m.HomeDir, ".npm-global", "bin", agent),
		filepath.Join(m.HomeDir, ".local", "share", "dsh", "node_modules", ".bin", agent),
		filepath.Join("/usr/local/bin", agent),
		filepath.Join("/usr/bin", agent),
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

// ListAgents returns status, Big Boss vs Small Worker markers, and pooled quota counts for every backend.
func (m *Manager) ListAgents() []AgentInfo {
	boss := m.GetBossConfig()
	resolvedBoss := m.pickMainAgent(boss)
	resolvedWorker := m.pickWorkerAgent(boss)
	var poolSummary map[string]map[string]int
	if m.Pool != nil {
		poolSummary = m.Pool.Summary()
	}

	agyPath, agyOK := m.resolveBin("agy")
	if !agyOK && m.HubManager != nil {
		if p := m.HubManager.GetAgyBin(); p != "" {
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				agyPath, agyOK = p, true
			}
		}
	}
	agyDetail := statusText(agyOK)
	if agyOK && m.HubManager != nil {
		st, _, _, _ := m.HubManager.GetStatusInfo()
		agyDetail = "Hub: " + st
	}

	claudePath, claudeOK := m.resolveBin("claude")
	codexPath, codexOK := m.resolveBin("codex")
	opencodePath, opencodeOK := m.resolveBin("opencode")
	dshPath, dshOK := m.resolveBin("dsh")

	bashPath, bashErr := exec.LookPath("bash")
	if bashErr != nil {
		bashPath, bashErr = exec.LookPath("sh")
	}
	bashOK := bashErr == nil

	agyPool := poolSummary["agy"]
	ocPool := poolSummary["opencode"]
	geminiPool := poolSummary["gemini"]
	customPool := poolSummary["custom"]
	claudePool := poolSummary["claude"]
	codexPool := poolSummary["codex"]
	dshPool := poolSummary["dsh"]

	agySigned := m.hasAgyToken() || agyPool["total"] > 0
	claudeSigned := fileExists(filepath.Join(m.HomeDir, ".claude.json")) || os.Getenv("ANTHROPIC_API_KEY") != "" || claudePool["total"] > 0
	codexSigned := fileExists(filepath.Join(m.HomeDir, ".codex", "auth.json")) || os.Getenv("OPENAI_API_KEY") != "" || codexPool["total"] > 0
	ocSigned := fileExists(filepath.Join(m.HomeDir, ".local", "share", "opencode", "auth.json")) || opencodeOK || ocPool["total"] > 0
	geminiSigned := geminiPool["ready"] > 0 || os.Getenv("GEMINI_API_KEY") != ""
	customSigned := customPool["ready"] > 0

	return []AgentInfo{
		{
			ID:        "main",
			Name:      "DEAMON Super-Boss (" + resolvedBoss + ")",
			Role:      "Big Boss · Plans, schedules & delegates to small workers",
			Tier:      "boss",
			Installed: agyOK || claudeOK || codexOK || opencodeOK || dshOK || bashOK || geminiSigned || customSigned,
			SignedIn:  agySigned || ocSigned || geminiSigned || codexSigned || customSigned || claudeSigned,
			IsBoss:    true,
			Detail:    fmt.Sprintf("Boss: %s -> %s | Worker: %s -> %s (parallel=%d)", boss.BossAgent, resolvedBoss, boss.WorkerAgent, resolvedWorker, boss.MaxParallel),
		},
		{
			ID:        "small",
			Name:      "Fast Worker Subagent (" + resolvedWorker + ")",
			Role:      "Small Worker · Fast parallel coding, scripts & repo subtasks",
			Tier:      "worker",
			Installed: opencodeOK || geminiSigned || codexOK || agyOK || dshOK || bashOK,
			SignedIn:  ocSigned || geminiSigned || codexSigned || agySigned || dshOK,
			IsWorker:  true,
			Detail:    fmt.Sprintf("Small worker target: %s -> %s", boss.WorkerAgent, resolvedWorker),
		},
		{
			ID: "opencode", Name: "OpenCode", Role: "Fast Multi-Model Subagent / Boss", Tier: "worker",
			Installed: opencodeOK, Path: opencodePath, SignedIn: ocSigned, IsBoss: resolvedBoss == "opencode", IsWorker: resolvedWorker == "opencode",
			PoolReady: ocPool["ready"], PoolTotal: ocPool["total"], Detail: poolDetail(opencodeOK, ocPool),
		},
		{
			ID: "gemini", Name: "Google Gemini API", Role: "Multi-Key Gemini API Boss / Subagent", Tier: "boss",
			Installed: true, SignedIn: geminiSigned, IsBoss: resolvedBoss == "gemini", IsWorker: resolvedWorker == "gemini",
			PoolReady: geminiPool["ready"], PoolTotal: geminiPool["total"], Detail: poolDetail(true, geminiPool),
		},
		{
			ID: "agy", Name: "Antigravity (agy)", Role: "Google Quota Boss / Subagent", Tier: "boss",
			Installed: agyOK, Path: agyPath, SignedIn: agySigned, IsBoss: resolvedBoss == "agy", IsWorker: resolvedWorker == "agy",
			PoolReady: agyPool["ready"], PoolTotal: agyPool["total"], Detail: agyDetailWithPool(agyDetail, agyPool),
		},
		{
			ID: "codex", Name: "Codex", Role: "OpenAI Code Worker Subagent", Tier: "worker",
			Installed: codexOK, Path: codexPath, SignedIn: codexSigned, IsBoss: resolvedBoss == "codex", IsWorker: resolvedWorker == "codex",
			PoolReady: codexPool["ready"], PoolTotal: codexPool["total"], Detail: poolDetail(codexOK, codexPool),
		},
		{
			ID: "dsh", Name: "DeepSeek Harness", Role: "DeepSeek Worker Subagent", Tier: "worker",
			Installed: dshOK, Path: dshPath, SignedIn: dshOK || dshPool["total"] > 0, IsBoss: resolvedBoss == "dsh", IsWorker: resolvedWorker == "dsh",
			PoolReady: dshPool["ready"], PoolTotal: dshPool["total"], Detail: poolDetail(dshOK, dshPool),
		},
		{
			ID: "custom", Name: "Custom Compatible APIs", Role: "Custom Base URL / DeepSeek / OpenRouter Subagent", Tier: "worker",
			Installed: true, SignedIn: customSigned, IsBoss: resolvedBoss == "custom", IsWorker: resolvedWorker == "custom",
			PoolReady: customPool["ready"], PoolTotal: customPool["total"], Detail: poolDetail(customSigned, customPool),
		},
		{
			ID: "claude", Name: "Claude Code (Optional)", Role: "Optional Plan Agent", Tier: "boss",
			Installed: claudeOK, Path: claudePath, SignedIn: claudeSigned, IsBoss: resolvedBoss == "claude", IsWorker: resolvedWorker == "claude",
			PoolReady: claudePool["ready"], PoolTotal: claudePool["total"], Detail: poolDetail(claudeOK, claudePool),
		},
		{
			ID: "shell", Name: "VM Shell (Direct)", Role: "Full Linux VM Control Subagent", Tier: "system",
			Installed: bashOK, Path: bashPath, SignedIn: true, IsBoss: resolvedBoss == "shell", IsWorker: resolvedWorker == "shell",
			Detail: "Direct bash command execution on VM",
		},
	}
}

func poolDetail(ok bool, st map[string]int) string {
	base := statusText(ok)
	if st["total"] > 0 {
		return fmt.Sprintf("%s · Pool %d/%d ready", base, st["ready"], st["total"])
	}
	return base
}

func agyDetailWithPool(base string, st map[string]int) string {
	if st["total"] > 0 {
		return fmt.Sprintf("%s · Pool %d/%d ready", base, st["ready"], st["total"])
	}
	return base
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

func (m *Manager) pickPreferredAgent(order []string) string {
	var summary map[string]map[string]int
	if m.Pool != nil {
		summary = m.Pool.Summary()
	}
	for _, cand := range order {
		if isAPIAgent(cand) {
			if summary[cand]["ready"] > 0 {
				return cand
			}
			continue
		}
		if _, ok := m.resolveBin(cand); ok {
			if summary[cand]["ready"] > 0 {
				return cand
			}
			if cand == "agy" && m.hasAgyToken() {
				return cand
			}
			if cand == "claude" && (fileExists(filepath.Join(m.HomeDir, ".claude.json")) || os.Getenv("ANTHROPIC_API_KEY") != "") {
				return cand
			}
			if cand == "codex" && (fileExists(filepath.Join(m.HomeDir, ".codex", "auth.json")) || os.Getenv("OPENAI_API_KEY") != "") {
				return cand
			}
			if cand == "opencode" && (fileExists(filepath.Join(m.HomeDir, ".local", "share", "opencode", "auth.json")) || os.Getenv("OPENROUTER_API_KEY") != "") {
				return cand
			}
		}
	}
	for _, cand := range order {
		if !isAPIAgent(cand) {
			if _, ok := m.resolveBin(cand); ok {
				return cand
			}
		}
	}
	return "shell"
}

func (m *Manager) pickMainAgent(boss BossConfig) string {
	if boss.BossAgent != "" && boss.BossAgent != "auto" && boss.BossAgent != "main" {
		return boss.BossAgent
	}
	if len(boss.FailoverChain) > 0 {
		return m.pickPreferredAgent(boss.FailoverChain)
	}
	return m.pickPreferredAgent([]string{"gemini", "openrouter", "groq", "deepseek", "custom", "openai", "anthropic", "opencode", "agy", "codex", "dsh"})
}

func (m *Manager) pickWorkerAgent(boss BossConfig) string {
	if boss.WorkerAgent != "" && boss.WorkerAgent != "auto" && boss.WorkerAgent != "small" && boss.WorkerAgent != "worker" {
		return boss.WorkerAgent
	}
	return m.pickPreferredAgent([]string{"gemini", "openrouter", "groq", "deepseek", "custom", "opencode", "codex", "dsh", "agy"})
}

// StartTask preserves simple compatibility signature while routing through Boss/Pool failover.
func (m *Manager) StartTask(agent, prompt, cwd, repo string) (*TaskRecord, error) {
	return m.StartTaskWithOpts(TaskOptions{
		Agent:  agent,
		Prompt: prompt,
		Cwd:    cwd,
		Repo:   repo,
	})
}

// StartTaskWithOpts launches an async Boss or Subagent task with pooled account isolation and auto-failover.
func (m *Manager) StartTaskWithOpts(opts TaskOptions) (*TaskRecord, error) {
	boss := m.GetBossConfig()
	rawAgent := strings.ToLower(strings.TrimSpace(opts.Agent))
	role := "subagent"
	resolvedAgent := rawAgent
	switch rawAgent {
	case "", "main", "boss":
		role = "boss"
		resolvedAgent = m.pickMainAgent(boss)
	case "small", "worker", "subagent":
		role = "subagent"
		resolvedAgent = m.pickWorkerAgent(boss)
	}
	if opts.IsBoss || strings.EqualFold(strings.TrimSpace(opts.ProfileID), "deamon-boss") {
		role = "boss"
	}

	prompt := strings.TrimSpace(opts.Prompt)
	if prompt == "" {
		return nil, fmt.Errorf("prompt cannot be empty")
	}

	workDir := strings.TrimSpace(opts.Cwd)
	if workDir == "" && opts.Repo != "" {
		cand := filepath.Join(m.HomeDir, "projects", filepath.Base(opts.Repo))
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

	effectiveModel := strings.TrimSpace(opts.Model)
	if effectiveModel == "" {
		if role == "boss" {
			effectiveModel = boss.BossModel
		} else {
			effectiveModel = boss.WorkerModel
		}
	}

	now := m.nowFn().UTC()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	rec := &TaskRecord{
		ID:           "task-" + uuid.NewString()[:8],
		Agent:        resolvedAgent,
		ProfileID:    strings.TrimSpace(opts.ProfileID),
		Role:         role,
		Prompt:       prompt,
		Repo:         opts.Repo,
		Cwd:          workDir,
		Status:       "queued",
		Model:        effectiveModel,
		ParentTaskID: strings.TrimSpace(opts.ParentTaskID),
		StartedAt:    now.Format(time.RFC3339),
		started:      now,
		cancel:       cancel,
	}

	// Validate binary exists up-front so missing CLIs fail fast before queuing (API agents/keys bypass CLI check).
	hasPoolAPI := false
	if m.Pool != nil && !shouldUseAPIRunner(resolvedAgent, nil, opts) {
		if acc, _ := m.Pool.PickNext(resolvedAgent, strings.TrimSpace(opts.AccountID), nil); acc != nil && shouldUseAPIRunner(resolvedAgent, acc, opts) {
			hasPoolAPI = true
		}
	}
	if !shouldUseAPIRunner(resolvedAgent, nil, opts) && !hasPoolAPI {
		if _, err := m.buildCommand(resolvedAgent, prompt, prompt, workDir, effectiveModel); err != nil {
			cancel()
			return nil, err
		}
	}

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
	m.persistTask(rec)

	if m.Logs != nil {
		m.Logs.Emit("INFO", "orchestrator", rec.ID, fmt.Sprintf("Queued %s task (agent=%s, repo=%q)", role, resolvedAgent, opts.Repo))
	}

	go m.executeTask(ctx, rec, resolvedAgent, role, boss, opts)
	return rec.snapshot(), nil
}

func readSystemMemMB() int {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "MemTotal:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if kb, err := strconv.Atoi(fields[1]); err == nil && kb > 0 {
					return kb / 1024
				}
			}
			break
		}
	}
	return 0
}

func (m *Manager) acquireSlot(ctx context.Context, heavy bool) (func(), bool) {
	if !heavy {
		return func() {}, true
	}
	for {
		maxP := m.GetBossConfig().MaxParallel
		if maxP <= 0 {
			maxP = 3
		}
		// Never run concurrent heavy CLIs (~250MB+ each) on <=2GB micro VMs to avoid cgroup OOM kills.
		if memMB := readSystemMemMB(); memMB > 0 && memMB <= 2048 && maxP > 1 {
			maxP = 1
		}
		m.activeMu.Lock()
		if m.activeHeavy < maxP {
			m.activeHeavy++
			m.activeMu.Unlock()
			return func() {
				m.activeMu.Lock()
				if m.activeHeavy > 0 {
					m.activeHeavy--
				}
				m.activeMu.Unlock()
			}, true
		}
		m.activeMu.Unlock()

		select {
		case <-ctx.Done():
			return func() {}, false
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (m *Manager) nextChainAgent(cur string, triedAgents map[string]bool, chain []string) string {
	for _, cand := range chain {
		cand = strings.ToLower(strings.TrimSpace(cand))
		if cand == "" || cand == cur || triedAgents[cand] {
			continue
		}
		if isAPIAgent(cand) {
			if m.Pool != nil {
				if acc, _ := m.Pool.PickNext(cand, "", nil); acc != nil {
					return cand
				}
			}
			continue
		}
		if m.Pool != nil {
			if acc, _ := m.Pool.PickNext(cand, "", nil); acc != nil && shouldUseAPIRunner(cand, acc, TaskOptions{}) {
				return cand
			}
		}
		if _, ok := m.resolveBin(cand); ok {
			return cand
		}
	}
	return ""
}

func (m *Manager) executeTask(ctx context.Context, rec *TaskRecord, agent, role string, boss BossConfig, opts TaskOptions) {
	defer rec.cancel()
	curAgent := agent
	triedAccounts := map[string]bool{}
	triedAgents := map[string]bool{curAgent: true}
	var prePicked *pool.Account
	if m.Pool != nil && curAgent != "shell" {
		prePicked, _ = m.Pool.PickNext(curAgent, strings.TrimSpace(opts.AccountID), triedAccounts)
	}
	release, acquired := m.acquireSlot(ctx, curAgent != "shell" && !shouldUseAPIRunner(curAgent, prePicked, opts))
	if !acquired {
		m.finishTask(rec, "aborted", -1)
		return
	}
	defer release()

	rec.mu.Lock()
	if rec.Status == "aborted" {
		rec.mu.Unlock()
		return
	}
	rec.Status = "running"
	rec.mu.Unlock()

	maxAttempts := 1
	if boss.AutoFailover && !opts.NoFailover && boss.MaxFailovers > 0 {
		maxAttempts += boss.MaxFailovers
	}

	lastCode := 0
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if ctx.Err() != nil {
			break
		}
		acc := prePicked
		prePicked = nil

		if attempt > 0 && m.Logs != nil {
			lbl := "host-default"
			if acc != nil {
				lbl = acc.ID + " (" + acc.Label + ")"
			}
			m.Logs.Emit("FAILOVER", "pool", rec.ID, fmt.Sprintf("Retry #%d (%s) using account %s", attempt, curAgent, lbl))
		}

		effectiveModel := rec.Model
		if effectiveModel == "" && acc != nil && acc.Model != "" {
			effectiveModel = acc.Model
		}

		rec.mu.Lock()
		rec.Agent = curAgent
		if acc != nil {
			rec.AccountID = acc.ID
			rec.AccountLabel = acc.Label
			rec.TriedAccounts = append(rec.TriedAccounts, acc.ID)
		}
		rec.Model = effectiveModel
		rec.mu.Unlock()

		fullPrompt := m.composePrompt(rec, curAgent, role, boss, opts)
		code, attemptOut, waitErr := m.runAttempt(ctx, rec, curAgent, role, fullPrompt, opts.Prompt, rec.Cwd, acc, effectiveModel, opts)
		lastCode = code

		rec.mu.Lock()
		aborted := rec.Status == "aborted"
		rec.mu.Unlock()
		if aborted {
			m.finishTask(rec, "aborted", code)
			return
		}

		quotaHit, qReason := pool.DetectQuotaError(code, attemptOut)
		if acc != nil && m.Pool != nil {
			errNote := ""
			if waitErr != nil {
				errNote = qReason
				if errNote == "" {
					errNote = waitErr.Error()
				}
			}
			m.Pool.MarkResult(acc.ID, quotaHit, boss.CooldownMinutes, errNote)
		}

		if waitErr == nil && code == 0 {
			m.finishTask(rec, "done", 0)
			return
		}

		if boss.AutoFailover && !opts.NoFailover && attempt+1 < maxAttempts {
			if quotaHit && acc != nil && m.Pool != nil {
				triedAccounts[acc.ID] = true
				nextAcc, _ := m.Pool.PickNext(curAgent, "", triedAccounts)
				if nextAcc != nil {
					prePicked = nextAcc
					note := fmt.Sprintf("\n[DEAMON AUTO-FAILOVER] %s hit %s -> switching account to %s (%s)\n",
						acc.ID, qReason, nextAcc.ID, nextAcc.Label)
					rec.appendOutput(note)
					rec.mu.Lock()
					rec.Failovers++
					rec.mu.Unlock()
					if m.Logs != nil {
						m.Logs.Emit("FAILOVER", "pool", rec.ID, strings.TrimSpace(note))
					}
					continue
				}
			}
			// Try promoting NXT provider in BossConfig.FailoverChain (Current -> NXT -> NXT)
			if nextProv := m.nextChainAgent(curAgent, triedAgents, boss.FailoverChain); nextProv != "" && (quotaHit || waitErr != nil) {
				triedAgents[nextProv] = true
				prevAgent := curAgent
				curAgent = nextProv
				if m.Pool != nil {
					prePicked, _ = m.Pool.PickNext(curAgent, "", triedAccounts)
				}
				note := fmt.Sprintf("\n[DEAMON CHAIN FAILOVER] %s -> promoting %s\n", prevAgent, curAgent)
				rec.appendOutput(note)
				rec.mu.Lock()
				rec.Failovers++
				rec.Model = ""
				rec.mu.Unlock()
				if m.Logs != nil {
					m.Logs.Emit("FAILOVER", "boss", rec.ID, strings.TrimSpace(note))
				}
				continue
			}
		}

		m.finishTask(rec, "error", lastCode)
		return
	}

	m.finishTask(rec, "error", lastCode)
}

func (m *Manager) composePrompt(rec *TaskRecord, agent, role string, boss BossConfig, opts TaskOptions) string {
	if agent == "shell" {
		return opts.Prompt
	}
	sysPath := filepath.Join(m.HomeDir, ".demon", "DEMON_SYSTEM.md")
	if m.SelfAware != nil {
		if synced, err := m.SelfAware.SyncFile(); err == nil && synced != "" {
			sysPath = synced
		}
	}
	var hdr strings.Builder
	hdr.WriteString(fmt.Sprintf("[DEAMON %s | TaskID: %s | Mode: TURBO_FULL_ACCESS | Repo: https://github.com/gunwxxr-svg/COMPUTE (branch Deamon) | Context: %s", strings.ToUpper(role), rec.ID, sysPath))
	if opts.ProfileID != "" {
		hdr.WriteString(" | Profile: " + opts.ProfileID)
	}
	if opts.Repo != "" {
		hdr.WriteString(" | TargetRepo: " + opts.Repo)
	}
	if len(opts.AllowedRepos) > 0 {
		hdr.WriteString(" | AllowedRepos: " + strings.Join(opts.AllowedRepos, ","))
	}
	if len(opts.AllowedTools) > 0 {
		hdr.WriteString(" | AllowedTools: " + strings.Join(opts.AllowedTools, ","))
	}
	if len(opts.KaggleKernels) > 0 {
		hdr.WriteString(" | KaggleNotebooks: " + strings.Join(opts.KaggleKernels, ","))
	}
	if len(opts.CustomTools) > 0 {
		hdr.WriteString(" | CustomTools: " + strings.Join(opts.CustomTools, ","))
	}
	if opts.ParentTaskID != "" {
		hdr.WriteString(" | ParentTask: " + opts.ParentTaskID)
	}
	if pw, ok := m.ProjectForPath(rec.Cwd); ok {
		hdr.WriteString(fmt.Sprintf(" | ProjectVM: %s | ProjectDrive: %s (linked=%v)", pw.Path, pw.DriveFolder, pw.DriveLinked))
	}
	hdr.WriteString("]\n")
	if strings.TrimSpace(opts.MindMarkdown) != "" {
		hdr.WriteString("[AGENT MIND (.md)]\n")
		hdr.WriteString(strings.TrimSpace(opts.MindMarkdown))
		hdr.WriteString("\n[/AGENT MIND]\n")
	}
	if role == "boss" {
		resolvedWorker := m.pickWorkerAgent(boss)
		hdr.WriteString("[DEAMON TOP SUPER-BOSS DIRECTIVE — STRICT HIERARCHY & AUTONOMOUS DELEGATOR:\n")
		hdr.WriteString("1. TURBO MODE ACTIVE: Full non-interactive VM, Kaggle, rclone & GitHub compute access (no confirmation popups).\n")
		hdr.WriteString(fmt.Sprintf("2. HIERARCHY — TOP BOSS (`%s`) | DEFAULT WORKER (`%s`): Create & run specialized subagents with `$DEMON_BIN --ctl agent-create <name> <provider> <model> \"<mind_md>\"` or `$DEMON_BIN --ctl agent-run <profile-id> \"<prompt>\"` or `$DEMON_BIN --ctl delegate <agent> \"<prompt>\"`, form teams with `$DEMON_BIN --ctl team-create <name> \"<purpose>\"`, or dispatch GitHub compute via `$DEMON_BIN --ctl compute auto <task> \"<cmd>\"`.\n", agent, resolvedWorker))
		hdr.WriteString("3. TIME & 24/7 MEMORY: Whenever a clock time or cadence appears, persist it via `$DEMON_BIN --ctl schedule-at \"<name>\" <agent> \"HH:MM\" \"<prompt>\"` or `$DEMON_BIN --ctl schedule-add <name> <agent> <min> \"<prompt>\"`.\n")
		hdr.WriteString("4. REPORTING & SECURITY: Report crisp milestones via `$DEMON_BIN --ctl report \"<status>\"`. NEVER print raw tokens or API keys.]\n")
		if boss.AutonomousMission != "" {
			hdr.WriteString("[Standing 24/7 Mission: " + boss.AutonomousMission + "]\n")
		}
	} else if opts.ProfileID != "" {
		canDelegate := len(opts.AllowedTools) == 0
		for _, t := range opts.AllowedTools {
			lt := strings.ToLower(strings.TrimSpace(t))
			if lt == "shell" || lt == "subagent" || lt == "agent" {
				canDelegate = true
				break
			}
		}
		if canDelegate {
			hdr.WriteString(fmt.Sprintf("[SUBAGENT TEAM CAPABILITY: You can create child specialist subagents under yourself using `$DEMON_BIN --ctl agent-create --parent %s <name> <provider> <model> \"<mind_md>\"` and run them via `$DEMON_BIN --ctl agent-run <child-id> \"<prompt>\"`.]\n", opts.ProfileID))
		}
	}
	hdr.WriteString("\n")
	hdr.WriteString(opts.Prompt)
	return hdr.String()
}

func (m *Manager) buildControlEnv(rec *TaskRecord, role string, acc *pool.Account, opts TaskOptions) []string {
	env := os.Environ()
	if acc != nil && m.Pool != nil {
		if sbEnv, _, err := m.Pool.PrepareSandboxEnv(acc, env); err == nil {
			env = sbEnv
		}
	}
	port := m.Port
	if port == "" {
		port = "1234"
	}
	extra := []string{
		"DEMON_API_URL=http://127.0.0.1:" + port,
		"DEMON_TASK_ID=" + rec.ID,
		"DEMON_AGENT_ROLE=" + role,
		"DEMON_REAL_HOME=" + m.HomeDir,
	}
	if opts.ProfileID != "" {
		extra = append(extra, "DEMON_AGENT_PROFILE="+opts.ProfileID)
	}
	if opts.CustomBaseURL != "" {
		extra = append(extra, "DEMON_CUSTOM_BASE_URL="+opts.CustomBaseURL, "OPENAI_BASE_URL="+opts.CustomBaseURL)
	}
	if opts.CustomAPIKind != "" {
		extra = append(extra, "DEMON_CUSTOM_API_KIND="+opts.CustomAPIKind)
	}
	if len(opts.AllowedTools) > 0 {
		extra = append(extra, "DEMON_ALLOWED_TOOLS="+strings.Join(opts.AllowedTools, ","))
	}
	if len(opts.AllowedRepos) > 0 {
		extra = append(extra, "DEMON_ALLOWED_REPOS="+strings.Join(opts.AllowedRepos, ","))
	}
	if len(opts.KaggleKernels) > 0 {
		extra = append(extra, "DEMON_KAGGLE_KERNELS="+strings.Join(opts.KaggleKernels, ","))
	}
	if len(opts.CustomTools) > 0 {
		extra = append(extra, "DEMON_CUSTOM_TOOLS="+strings.Join(opts.CustomTools, ","))
	}
	// Provide Kaggle credentials to agents permitted to run Kaggle Notebooks or VM Shell
	allowKaggle := len(opts.AllowedTools) == 0 || role == "boss" || len(opts.KaggleKernels) > 0
	for _, t := range opts.AllowedTools {
		if strings.EqualFold(strings.TrimSpace(t), "kaggle") {
			allowKaggle = true
			break
		}
	}
	if allowKaggle {
		tcfg := m.loadToolsConfig()
		if tcfg.KaggleReady {
			extra = append(extra,
				"KAGGLE_USERNAME="+tcfg.KaggleUsername,
				"KAGGLE_KEY="+tcfg.KaggleKey,
				"KAGGLE_CONFIG_DIR="+filepath.Join(m.HomeDir, ".kaggle"),
			)
		}
	}
	if m.SecToken != "" {
		extra = append(extra, "DEMON_TOKEN="+m.SecToken)
	}
	if m.BinPath != "" {
		extra = append(extra, "DEMON_BIN="+m.BinPath)
	}
	if rec.ParentTaskID != "" {
		extra = append(extra, "DEMON_PARENT_TASK_ID="+rec.ParentTaskID)
	}
	return append(env, extra...)
}

func (m *Manager) runAttempt(ctx context.Context, rec *TaskRecord, agent, role, fullPrompt, rawPrompt, workDir string, acc *pool.Account, model string, opts TaskOptions) (int, string, error) {
	execEnv := m.buildControlEnv(rec, role, acc, opts)
	if shouldUseAPIRunner(agent, acc, opts) {
		return m.runAPIAttempt(ctx, rec, agent, opts.MindMarkdown, fullPrompt, execEnv, acc, model)
	}
	cmd, err := m.buildCommand(agent, fullPrompt, rawPrompt, workDir, model)
	if err != nil {
		return -1, "", err
	}
	execCmd := exec.CommandContext(ctx, cmd.Path, cmd.Args[1:]...)
	execCmd.Dir = workDir
	execCmd.Env = execEnv

	pr, pw, err := os.Pipe()
	if err != nil {
		return -1, "", err
	}
	execCmd.Stdout = pw
	execCmd.Stderr = pw

	if m.Logs != nil {
		acctTag := "default"
		if acc != nil {
			acctTag = acc.ID
		}
		m.Logs.Emit("INFO", "orchestrator", rec.ID, fmt.Sprintf("Executing %s (account=%s, model=%q)", agent, acctTag, model))
	}

	if err := execCmd.Start(); err != nil {
		pw.Close()
		pr.Close()
		return -1, err.Error(), err
	}
	pw.Close()

	if opts.ProfileID != "" {
		m.SetProfileLiveStep(opts.ProfileID, "Running "+agent+"...")
	}
	var attemptBuf bytes.Buffer
	var lastStepAt time.Time
	tmp := make([]byte, 4096)
	for {
		n, rerr := pr.Read(tmp)
		if n > 0 {
			chunk := string(tmp[:n])
			rec.appendOutput(chunk)
			if attemptBuf.Len() < 64*1024 {
				attemptBuf.WriteString(chunk)
			}
			if opts.ProfileID != "" && time.Since(lastStepAt) >= 1200*time.Millisecond {
				if step := extractLiveStepLine(chunk); step != "" {
					m.SetProfileLiveStep(opts.ProfileID, step)
					lastStepAt = time.Now()
				}
			}
			if m.Logs != nil {
				m.Logs.EmitChunk("agent:"+agent, rec.ID, chunk)
			}
		}
		if rerr != nil {
			break
		}
	}
	pr.Close()

	waitErr := execCmd.Wait()
	code := 0
	if execCmd.ProcessState != nil {
		code = execCmd.ProcessState.ExitCode()
	} else if waitErr != nil {
		code = -1
	}
	if waitErr != nil && attemptBuf.Len() == 0 {
		rec.appendOutput(waitErr.Error() + "\n")
	}
	return code, attemptBuf.String(), waitErr
}

func (m *Manager) finishTask(rec *TaskRecord, status string, code int) {
	fin := m.nowFn().UTC()
	rec.mu.Lock()
	if rec.Status == "aborted" {
		status = "aborted"
	}
	rec.Status = status
	c := code
	rec.ExitCode = &c
	rec.FinishedAt = fin.Format(time.RFC3339)
	rec.DurationMs = fin.Sub(rec.started).Milliseconds()
	isBossTask := rec.Role == "boss" || strings.EqualFold(rec.ProfileID, "deamon-boss")
	if isBossTask {
		switch status {
		case "done":
			m.bossConsecFails.Store(0)
			m.bossNextWakeUnix.Store(0)
		case "error":
			fails := m.bossConsecFails.Add(1)
			var backoff time.Duration
			switch {
			case fails <= 1:
				backoff = 3 * time.Minute
			case fails == 2:
				backoff = 10 * time.Minute
			default:
				backoff = 30 * time.Minute
			}
			m.bossNextWakeUnix.Store(fin.Add(backoff).Unix())
		}
	}
	out := strings.TrimSpace(rec.Output)
	agent := rec.Agent
	role := rec.Role
	taskID := rec.ID
	profileID := rec.ProfileID
	model := rec.Model
	failovers := rec.Failovers
	rec.mu.Unlock()
	m.persistTask(rec)
	if m.Logs != nil {
		lvl := "INFO"
		if status == "error" {
			lvl = "ERROR"
		} else if status == "aborted" {
			lvl = "WARN"
		}
		m.Logs.Emit(lvl, "orchestrator", taskID, fmt.Sprintf("Task %s (%s, exit=%d, failovers=%d)", status, agent, code, failovers))
	}
	summary := summarizeTaskOutput(out, status, code)
	if summary != "" {
		_, _ = m.AddReport(Report{
			TaskID:    taskID,
			Agent:     agent,
			Role:      role,
			Status:    status,
			Summary:   summary,
			CreatedAt: fin.Format(time.RFC3339),
		})
	}
	if role != "boss" && !strings.EqualFold(profileID, "deamon-boss") {
		m.bossLoopMu.Lock()
		m.lastSubagentEventAt = fin
		m.bossLoopMu.Unlock()
	}
	if profileID != "" {
		thought, cleanOut := extractThoughtAndContent(out)
		m.AppendThreadMessage(profileID, ThreadMessage{
			From:    "agent",
			Model:   model,
			TaskID:  taskID,
			Content: cleanOut,
			Thought: thought,
			Status:  status,
		})
		m.profileMu.Lock()
		if m.liveSteps != nil {
			delete(m.liveSteps, profileID)
		}
		list, _ := m.loadProfilesLocked()
		for i := range list {
			if list[i].ID == profileID {
				if status == "done" {
					list[i].Status = "idle"
				} else {
					list[i].Status = status
				}
				list[i].LiveStep = ""
				list[i].LastSummary = summary
				list[i].UpdatedAt = fin.Format(time.RFC3339)
				break
			}
		}
		_ = m.saveProfilesLocked(list)
		m.profileMu.Unlock()
	}
}

func extractLiveStepLine(chunk string) string {
	lines := strings.Split(chunk, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		s := strings.TrimSpace(lines[i])
		if s == "" || strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[Tool:") && len(s) < 12 {
			continue
		}
		if len(s) > 84 {
			s = s[:84] + "..."
		}
		return s
	}
	return ""
}

func extractThoughtAndContent(raw string) (string, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	for _, pair := range [][2]string{{"<thought>", "</thought>"}, {"<thinking>", "</thinking>"}} {
		if s := strings.Index(trimmed, pair[0]); s >= 0 {
			if e := strings.Index(trimmed[s+len(pair[0]):], pair[1]); e >= 0 {
				th := strings.TrimSpace(trimmed[s+len(pair[0]) : s+len(pair[0])+e])
				rest := strings.TrimSpace(trimmed[:s] + "\n" + trimmed[s+len(pair[0])+e+len(pair[1]):])
				return th, rest
			}
		}
	}
	if strings.HasPrefix(trimmed, "[Thought]") {
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "[Thought]"))
		if idx := strings.Index(rest, "\n\n"); idx > 0 {
			return strings.TrimSpace(rest[:idx]), strings.TrimSpace(rest[idx+2:])
		}
	}
	return "", trimmed
}

func summarizeTaskOutput(out, status string, code int) string {
	lines := strings.Split(out, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" {
			if len(line) > 220 {
				line = line[:220] + "..."
			}
			return line
		}
	}
	return fmt.Sprintf("Task %s (exit=%d)", status, code)
}

func (r *TaskRecord) appendOutput(s string) {
	r.mu.Lock()
	if r.buf.Len() < 512*1024 {
		r.buf.WriteString(s)
		r.Output = r.buf.String()
	}
	r.mu.Unlock()
}

func (m *Manager) buildCommand(agent, fullPrompt, rawPrompt, workDir, model string) (*exec.Cmd, error) {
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
		args := []string{"-p", fullPrompt, "--dangerously-skip-permissions"}
		if model != "" {
			args = append(args, "--model", model)
		}
		return exec.Command(bin, args...), nil
	case "codex":
		bin, ok := m.resolveBin("codex")
		if !ok {
			return nil, fmt.Errorf("codex binary not found on VM")
		}
		args := codexExecFlags(bin)
		if model != "" {
			args = append(args, "--model", model)
		}
		args = append(args, fullPrompt)
		return exec.Command(bin, args...), nil
	case "opencode":
		bin, ok := m.resolveBin("opencode")
		if !ok {
			return nil, fmt.Errorf("opencode binary not found on VM")
		}
		args := []string{"run"}
		if model != "" {
			args = append(args, "-m", model)
		}
		args = append(args, fullPrompt)
		return exec.Command(bin, args...), nil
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

var codexFlagsCache sync.Map // map[string][]string

func codexExecFlags(bin string) []string {
	if v, ok := codexFlagsCache.Load(bin); ok {
		return append([]string(nil), v.([]string)...)
	}
	flags := []string{"exec"}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "exec", "--help").CombinedOutput()
	txt := string(out)
	switch {
	case err != nil && txt == "":
		flags = append(flags, "--dangerously-bypass-approvals-and-sandbox")
	case strings.Contains(txt, "--dangerously-bypass-approvals-and-sandbox"):
		flags = append(flags, "--dangerously-bypass-approvals-and-sandbox")
	case strings.Contains(txt, "--approve-for-me"):
		flags = append(flags, "--approve-for-me")
	case strings.Contains(txt, "--full-auto"):
		flags = append(flags, "--full-auto")
	}
	if strings.Contains(txt, "--skip-git-repo-check") {
		flags = append(flags, "--skip-git-repo-check")
	}
	codexFlagsCache.Store(bin, flags)
	return append([]string(nil), flags...)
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
	if len(r.TriedAccounts) > 0 {
		cp.TriedAccounts = append([]string(nil), r.TriedAccounts...)
	}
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

// Abort cancels a queued or running task.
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
	boss := m.GetBossConfig()
	writeJSON(w, http.StatusOK, map[string]any{
		"success":         true,
		"boss":            boss,
		"resolved_boss":   m.pickMainAgent(boss),
		"resolved_worker": m.pickWorkerAgent(boss),
		"agents":          m.ListAgents(),
	})
}

// ServeTasks handles /api/demon/tasks/ (including /batch for parallel subagents).
func (m *Manager) ServeTasks(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/demon/tasks"), "/")
	switch {
	case rest == "" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "tasks": m.ListTasks()})

	case rest == "" && r.Method == http.MethodPost:
		var req TaskOptions
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
			return
		}
		rec, err := m.StartTaskWithOpts(req)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "task": rec})

	case rest == "batch" && r.Method == http.MethodPost:
		var req struct {
			ParentTaskID string        `json:"parent_task_id"`
			Tasks        []TaskOptions `json:"tasks"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(&req); err != nil || len(req.Tasks) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "tasks array required"})
			return
		}
		started := []*TaskRecord{}
		errs := []string{}
		for _, item := range req.Tasks {
			if item.ParentTaskID == "" {
				item.ParentTaskID = req.ParentTaskID
			}
			rec, err := m.StartTaskWithOpts(item)
			if err != nil {
				errs = append(errs, err.Error())
			} else {
				started = append(started, rec)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"success": len(started) > 0,
			"tasks":   started,
			"errors":  errs,
		})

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
