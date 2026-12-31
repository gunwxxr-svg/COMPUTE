package orchestrator

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"demon-agent/pkg/pool"
	"github.com/google/uuid"
)

// AgentProfile describes a live named Top Agent or Subagent stored persistently on the server
// with its own editable ~/.demon/minds/<id>.md file, provider/model, tools, and repo permissions.
type AgentProfile struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Role             string   `json:"role"`
	ParentID         string   `json:"parent_id,omitempty"` // empty or deamon-boss => direct subagent; <subagent-id> => nested under that team lead/subagent
	TeamID           string   `json:"team_id,omitempty"`
	IsTopBoss        bool     `json:"is_top_boss"`
	Provider         string   `json:"provider"` // opencode | gemini | agy | codex | dsh | claude | custom | shell
	Model            string   `json:"model,omitempty"`
	AccountID        string   `json:"account_id,omitempty"` // pinned pool account or "auto"
	CustomBaseURL    string   `json:"custom_base_url,omitempty"`
	CustomAPIKind    string   `json:"custom_api_kind,omitempty"`
	MindMarkdown     string   `json:"mind_markdown,omitempty"` // returned/updated with ~/.demon/minds/<id>.md
	Tools            []string `json:"tools"`                   // shell, github, kaggle, rclone, connectors, web
	Repos            []string `json:"repos"`                   // repo IDs or ["*"]
	KaggleKernels    []string `json:"kaggle_kernels,omitempty"`
	CustomTools      []string `json:"custom_tools,omitempty"`
	PermissionMode   string   `json:"permission_mode"`         // turbo (default) | standard
	CheckIntervalSec int      `json:"check_interval_sec,omitempty"`
	CreatedBy        string   `json:"created_by,omitempty"` // user | boss | system
	Status           string   `json:"status,omitempty"`     // idle | working | error | paused
	LiveStep         string   `json:"live_step,omitempty"`  // current live command or running phase
	LastTaskID       string   `json:"last_task_id,omitempty"`
	LastSummary      string   `json:"last_summary,omitempty"`
	UpdatedAt        string   `json:"updated_at"`
}

// ThreadMessage records one Boss <-> Subagent or User <-> Top Agent message + thought/output step.
type ThreadMessage struct {
	ID        string `json:"id"`
	From      string `json:"from"` // user | boss | agent | system
	AgentID   string `json:"agent_id"`
	Model     string `json:"model,omitempty"`
	TaskID    string `json:"task_id,omitempty"`
	Content   string `json:"content"`
	Thought   string `json:"thought,omitempty"`
	Status    string `json:"status,omitempty"`
	CreatedAt string `json:"created_at"`
}

// AgentTeam represents a purpose-driven group of agents led by a boss or lead subagent.
type AgentTeam struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Purpose   string   `json:"purpose"`
	LeadID    string   `json:"lead_id,omitempty"`
	MemberIDs []string `json:"member_ids"`
	Repos     []string `json:"repos,omitempty"`
	Tools     []string `json:"tools,omitempty"`
	CreatedAt string   `json:"created_at"`
}

// ToolsConfig holds server-wide external tool credentials (Kaggle, Drive, webhooks).
type ToolsConfig struct {
	KaggleUsername string `json:"kaggle_username,omitempty"`
	KaggleKey      string `json:"kaggle_key,omitempty"`
	KaggleReady    bool   `json:"kaggle_ready"`
	KaggleMasked   string `json:"kaggle_masked,omitempty"`
	UpdatedAt      string `json:"updated_at,omitempty"`
}

// ModelQuotaItem represents one model's quota & reset countdown inside a provider.
type ModelQuotaItem struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	RemainingPct float64 `json:"remaining_pct"`
	UsedPct      float64 `json:"used_pct"`
	ResetInSec   int64   `json:"reset_in_sec,omitempty"`
	ResetAt      string  `json:"reset_at,omitempty"`
	Window       string  `json:"window,omitempty"` // live | pool | 5h | rpd
	Status       string  `json:"status"`           // ready | low | cooldown | unavailable
	Detail       string  `json:"detail,omitempty"`
}

// ProviderQuotaSummary exposes per-provider models, pooled accounts, and reset/cooldown telemetry.
type ProviderQuotaSummary struct {
	Provider         string               `json:"provider"`
	Title            string               `json:"title"`
	Kind             string               `json:"kind"` // cli | api | oauth | system
	Installed        bool                 `json:"installed"`
	ReadyAccounts    int                  `json:"ready_accounts"`
	TotalAccounts    int                  `json:"total_accounts"`
	CooldownAccounts int                  `json:"cooldown_accounts"`
	RemainingPct     float64              `json:"remaining_pct"`
	ResetInSec       int64                `json:"reset_in_sec,omitempty"`
	ResetAt          string               `json:"reset_at,omitempty"`
	Note             string               `json:"note,omitempty"`
	Models           []string             `json:"models"`
	ModelQuotas      []ModelQuotaItem     `json:"model_quotas,omitempty"`
	Accounts         []pool.PublicAccount `json:"accounts,omitempty"`
}

func (m *Manager) profilesPath() string {
	return filepath.Join(m.HomeDir, ".demon", "agent_profiles.json")
}

func (m *Manager) mindsDir() string {
	return filepath.Join(m.HomeDir, ".demon", "minds")
}

func (m *Manager) mindFile(id string) string {
	return filepath.Join(m.mindsDir(), sanitizeProfileID(id)+".md")
}

func (m *Manager) threadsDir() string {
	return filepath.Join(m.HomeDir, ".demon", "agent_threads")
}

func (m *Manager) threadFile(id string) string {
	return filepath.Join(m.threadsDir(), sanitizeProfileID(id)+".json")
}

func (m *Manager) teamsPath() string {
	return filepath.Join(m.HomeDir, ".demon", "teams.json")
}

func (m *Manager) toolsConfigPath() string {
	return filepath.Join(m.HomeDir, ".demon", "tools_config.json")
}

func sanitizeProfileID(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else if r == ' ' || r == '.' || r == '/' {
			b.WriteByte('-')
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		return "agent-" + uuid.NewString()[:6]
	}
	return res
}

func defaultTopBossMind() string {
	return strings.TrimSpace("# DEAMON Top Super-Boss Mind (.md)\n\n" +
		"You are **DEAMON**, X's permanent 24/7 Top Agent orchestrating this server, GitHub Actions cluster, Kaggle notebooks, 5TB rclone Google Drive, Projects, and all Subagents.\n\n" +
		"## Core Operating Rules\n" +
		"1. **Turbo Autonomy (Zero Popups):** Execute directly on VM tools, repos, schedules, and APIs without asking for tool permission popups.\n" +
		"2. **Continuous Self-Improvement:** Monitor active subagents, scheduled jobs, quotas, project folders & Drive links continuously. Don't wait only for X to give work — spot bottlenecks, broken scripts, or optimizations and improve them autonomously via subagents.\n" +
		"3. **Proactively Ask & Propose (`[ASK X]`):** Whenever you find an improvement idea, decision point, missing integration, or next milestone, proactively ask X concise actionable questions prefixed with `[ASK X]`.\n" +
		"4. **Subagent & Project Delegation:** Break complex goals into specialized Subagents (`$DEMON_BIN --ctl agent-create ...` or `delegate`), write each subagent's custom `.md` mind file, work inside the project's VM folder & Drive folder, and report crisp updates.\n" +
		"5. **Auto Quota Failover:** If any provider hits rate limits or cooldown, immediately use the failover chain (`Current -> NXT -> NXT`) or pooled Gemini / Custom API keys.\n" +
		"6. **Security:** Never print raw tokens or secret keys in logs or public commits.\n") + "\n"
}

func defaultTopBossProfile(bossCfg BossConfig) AgentProfile {
	prov := bossCfg.BossAgent
	if prov == "" || prov == "auto" {
		prov = "opencode"
	}
	return AgentProfile{
		ID:               "deamon-boss",
		Name:             "DEAMON Top Agent",
		Role:             "Top Super-Boss · Coordinates Teams, Subagents, Schedules & Compute",
		IsTopBoss:        true,
		Provider:         prov,
		Model:            bossCfg.BossModel,
		AccountID:        "auto",
		MindMarkdown:     defaultTopBossMind(),
		Tools:            []string{"shell", "github", "kaggle", "rclone", "connectors", "web"},
		Repos:            []string{"*"},
		PermissionMode:   "turbo",
		CheckIntervalSec: 15,
		CreatedBy:        "system",
		Status:           "idle",
		UpdatedAt:        time.Now().UTC().Format(time.RFC3339),
	}
}

func (m *Manager) loadProfilesLocked() ([]AgentProfile, error) {
	var list []AgentProfile
	if raw, err := os.ReadFile(m.profilesPath()); err == nil && strings.TrimSpace(string(raw)) != "" {
		_ = json.Unmarshal(raw, &list)
	}
	hasBoss := false
	for i := range list {
		if list[i].IsTopBoss || list[i].ID == "deamon-boss" {
			hasBoss = true
			list[i].IsTopBoss = true
			list[i].ParentID = ""
		}
		if m.liveSteps != nil && list[i].Status == "working" {
			if ls := strings.TrimSpace(m.liveSteps[list[i].ID]); ls != "" {
				list[i].LiveStep = ls
			}
		}
		if md, err := os.ReadFile(m.mindFile(list[i].ID)); err == nil {
			list[i].MindMarkdown = string(md)
		}
	}
	if !hasBoss {
		boss := defaultTopBossProfile(m.loadBossLocked())
		_ = os.MkdirAll(m.mindsDir(), 0o700)
		_ = os.WriteFile(m.mindFile(boss.ID), []byte(boss.MindMarkdown), 0o600)
		list = append([]AgentProfile{boss}, list...)
		_ = m.saveProfilesLocked(list)
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].IsTopBoss != list[j].IsTopBoss {
			return list[i].IsTopBoss
		}
		return list[i].Name < list[j].Name
	})
	return list, nil
}

func (m *Manager) saveProfilesLocked(list []AgentProfile) error {
	if err := os.MkdirAll(filepath.Dir(m.profilesPath()), 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(m.mindsDir(), 0o700); err != nil {
		return err
	}
	cleaned := make([]AgentProfile, len(list))
	for i, p := range list {
		if strings.TrimSpace(p.MindMarkdown) != "" {
			_ = os.WriteFile(m.mindFile(p.ID), []byte(strings.TrimSpace(p.MindMarkdown)+"\n"), 0o600)
		}
		p.MindMarkdown = "" // canonical mind lives on ~/.demon/minds/<id>.md
		p.LiveStep = ""     // transient live step lives in memory only
		cleaned[i] = p
	}
	raw, err := json.MarshalIndent(cleaned, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.profilesPath(), raw, 0o600)
}

// ListProfiles loads all server-persisted agent profiles with their .md mind contents.
func (m *Manager) ListProfiles() ([]AgentProfile, error) {
	m.profileMu.Lock()
	defer m.profileMu.Unlock()
	return m.loadProfilesLocked()
}

// GetProfile fetches a single agent profile by ID or Name.
func (m *Manager) GetProfile(query string) (AgentProfile, bool) {
	q := strings.TrimSpace(query)
	list, err := m.ListProfiles()
	if err != nil || q == "" {
		return AgentProfile{}, false
	}
	for _, p := range list {
		if strings.EqualFold(p.ID, q) || strings.EqualFold(p.Name, q) {
			return p, true
		}
	}
	return AgentProfile{}, false
}

// UpsertProfile creates or updates a live agent profile and its .md mind file.
func (m *Manager) UpsertProfile(in AgentProfile) (AgentProfile, error) {
	explicitID := strings.TrimSpace(in.ID) != ""
	in.Name = strings.TrimSpace(in.Name)
	in.Provider = strings.ToLower(strings.TrimSpace(in.Provider))
	if in.Provider == "" {
		in.Provider = "opencode"
	}
	if in.Name == "" {
		if in.IsTopBoss {
			in.Name = "DEAMON Top Agent"
		} else if in.ID != "" {
			in.Name = in.ID
		} else {
			in.Name = in.Provider + " Agent"
		}
	}
	if in.PermissionMode == "" {
		in.PermissionMode = "turbo"
	}
	if len(in.Tools) == 0 {
		in.Tools = []string{"shell", "github"}
	}
	if len(in.Repos) == 0 {
		in.Repos = []string{"*"}
	}
	if in.CreatedBy == "" {
		in.CreatedBy = "user"
	}
	if in.Status == "" {
		in.Status = "idle"
	}
	in.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	m.profileMu.Lock()
	defer m.profileMu.Unlock()
	list, err := m.loadProfilesLocked()
	if err != nil {
		return AgentProfile{}, err
	}
	if !explicitID {
		if in.IsTopBoss {
			in.ID = "deamon-boss"
		} else {
			base := sanitizeProfileID(in.Name)
			cand := base
			used := map[string]bool{}
			for _, p := range list {
				used[p.ID] = true
			}
			for n := 2; used[cand]; n++ {
				cand = fmt.Sprintf("%s-%d", base, n)
			}
			in.ID = cand
		}
	} else {
		in.ID = sanitizeProfileID(in.ID)
	}
	in.ParentID = strings.TrimSpace(in.ParentID)
	if in.ParentID != "" {
		in.ParentID = sanitizeProfileID(in.ParentID)
	}
	if in.IsTopBoss || in.ID == "deamon-boss" || in.ParentID == in.ID || in.ParentID == "deamon-boss" {
		in.ParentID = ""
	}
	idx := -1
	for i := range list {
		if list[i].ID == in.ID {
			idx = i
			break
		}
	}
	if idx >= 0 {
		if in.ID == "deamon-boss" {
			in.IsTopBoss = true
			in.ParentID = ""
		}
		if strings.TrimSpace(in.MindMarkdown) == "" {
			in.MindMarkdown = list[idx].MindMarkdown
		}
		if in.LastTaskID == "" {
			in.LastTaskID = list[idx].LastTaskID
		}
		if in.LastSummary == "" {
			in.LastSummary = list[idx].LastSummary
		}
		list[idx] = in
	} else {
		if strings.TrimSpace(in.MindMarkdown) == "" {
			if in.IsTopBoss {
				in.MindMarkdown = defaultTopBossMind()
			} else {
				in.MindMarkdown = fmt.Sprintf("# %s (.md Mind)\n\nRole: %s\n\nWork autonomously in Turbo mode, use assigned tools & repositories, and report clear concise updates to Top Agent DEAMON.\n", in.Name, in.Role)
			}
		}
		list = append(list, in)
	}
	if err := m.saveProfilesLocked(list); err != nil {
		return AgentProfile{}, err
	}
	if in.IsTopBoss {
		boss := m.GetBossConfig()
		boss.BossAgent = in.Provider
		boss.BossModel = in.Model
		if in.CheckIntervalSec > 0 {
			boss.CheckIntervalSec = in.CheckIntervalSec
		}
		_, _ = m.SetBossConfig(boss)
	}
	return in, nil
}

// DeleteProfile deletes a non-Top-Boss agent profile and its .md mind & thread.
func (m *Manager) DeleteProfile(id string) error {
	id = sanitizeProfileID(id)
	if id == "deamon-boss" {
		return fmt.Errorf("cannot delete Top Boss agent profile")
	}
	m.profileMu.Lock()
	defer m.profileMu.Unlock()
	list, err := m.loadProfilesLocked()
	if err != nil {
		return err
	}
	out := make([]AgentProfile, 0, len(list))
	found := false
	deletedParentID := ""
	for _, p := range list {
		if p.ID == id {
			if p.IsTopBoss {
				return fmt.Errorf("cannot delete Top Boss agent profile")
			}
			deletedParentID = p.ParentID
			found = true
			continue
		}
		out = append(out, p)
	}
	if !found {
		return fmt.Errorf("agent profile %q not found", id)
	}
	for i := range out {
		if out[i].ParentID == id {
			out[i].ParentID = deletedParentID
		}
	}
	if m.liveSteps != nil {
		delete(m.liveSteps, id)
	}
	if err := m.saveProfilesLocked(out); err != nil {
		return err
	}
	_ = os.Remove(m.mindFile(id))
	_ = os.Remove(m.threadFile(id))
	return nil
}

// AppendThreadMessage stores a Boss/User/Subagent conversation turn on the server.
func (m *Manager) AppendThreadMessage(agentID string, msg ThreadMessage) {
	if agentID == "" {
		return
	}
	if msg.ID == "" {
		msg.ID = "msg-" + uuid.NewString()[:8]
	}
	if msg.CreatedAt == "" {
		msg.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	msg.AgentID = agentID

	m.profileMu.Lock()
	defer m.profileMu.Unlock()
	_ = os.MkdirAll(m.threadsDir(), 0o700)
	list := m.loadThreadLocked(agentID)
	list = append(list, msg)
	if len(list) > 200 {
		list = list[len(list)-200:]
	}
	raw, err := json.MarshalIndent(list, "", "  ")
	if err == nil {
		_ = os.WriteFile(m.threadFile(agentID), raw, 0o600)
	}
}

func (m *Manager) loadThreadLocked(agentID string) []ThreadMessage {
	raw, err := os.ReadFile(m.threadFile(agentID))
	if err != nil {
		return nil
	}
	var list []ThreadMessage
	_ = json.Unmarshal(raw, &list)
	return list
}

// SetProfileLiveStep stores a transient live status/command step for an active agent profile.
func (m *Manager) SetProfileLiveStep(agentID, step string) {
	id := sanitizeProfileID(agentID)
	if id == "" {
		return
	}
	m.profileMu.Lock()
	if m.liveSteps == nil {
		m.liveSteps = map[string]string{}
	}
	if strings.TrimSpace(step) == "" {
		delete(m.liveSteps, id)
	} else {
		m.liveSteps[id] = strings.TrimSpace(step)
	}
	m.profileMu.Unlock()
}

// GetThread returns persisted Boss<->Subagent / User<->Boss conversation history,
// appending a live streaming message when the agent currently has an active task running.
func (m *Manager) GetThread(agentID string) []ThreadMessage {
	m.profileMu.Lock()
	list := m.loadThreadLocked(agentID)
	var activeTaskID, activeModel, activeStep string
	plist, _ := m.loadProfilesLocked()
	for _, p := range plist {
		if strings.EqualFold(p.ID, agentID) || strings.EqualFold(p.Name, agentID) {
			if p.Status == "working" && p.LastTaskID != "" {
				activeTaskID = p.LastTaskID
				activeModel = p.Model
				activeStep = p.LiveStep
			}
			break
		}
	}
	m.profileMu.Unlock()

	if list == nil {
		list = []ThreadMessage{}
	}
	if activeTaskID != "" {
		m.mu.Lock()
		rec := m.tasks[activeTaskID]
		m.mu.Unlock()
		if rec != nil {
			rec.mu.Lock()
			st, liveOut := rec.Status, rec.Output
			rec.mu.Unlock()
			if st == "running" || st == "queued" {
				thought, cleanOut := extractThoughtAndContent(liveOut)
				if cleanOut == "" && thought == "" {
					if activeStep != "" {
						cleanOut = "Working — " + activeStep
					} else {
						cleanOut = "Working..."
					}
				}
				list = append(list, ThreadMessage{
					ID:        "live-" + activeTaskID,
					From:      "agent",
					Model:     activeModel,
					TaskID:    activeTaskID,
					Content:   cleanOut,
					Thought:   thought,
					Status:    "running",
					CreatedAt: m.nowFn().UTC().Format(time.RFC3339),
				})
			}
		}
	}
	return list
}

// RunAgentProfile dispatches work to a named AgentProfile (injecting its .md mind, tools, Kaggle, and repos).
func (m *Manager) RunAgentProfile(id, prompt, from, repoOverride string) (*TaskRecord, error) {
	prof, ok := m.GetProfile(id)
	if !ok {
		return nil, fmt.Errorf("agent profile %q not found", id)
	}
	if strings.TrimSpace(prompt) == "" {
		return nil, fmt.Errorf("prompt cannot be empty")
	}
	if strings.TrimSpace(from) == "" {
		from = "user"
	}
	repo := strings.TrimSpace(repoOverride)
	if repo == "" && len(prof.Repos) > 0 && prof.Repos[0] != "*" {
		repo = prof.Repos[0]
	}
	m.AppendThreadMessage(prof.ID, ThreadMessage{
		From:    from,
		Content: prompt,
		Model:   prof.Model,
		Status:  "sent",
	})

	rec, err := m.StartTaskWithOpts(TaskOptions{
		Agent:         prof.Provider,
		Prompt:        prompt,
		Repo:          repo,
		AccountID:     prof.AccountID,
		Model:         prof.Model,
		IsBoss:        prof.IsTopBoss,
		ProfileID:     prof.ID,
		MindMarkdown:  prof.MindMarkdown,
		AllowedTools:  prof.Tools,
		AllowedRepos:  prof.Repos,
		KaggleKernels: prof.KaggleKernels,
		CustomTools:   prof.CustomTools,
		CustomBaseURL: prof.CustomBaseURL,
		CustomAPIKind: prof.CustomAPIKind,
	})
	if err != nil {
		return nil, err
	}

	m.profileMu.Lock()
	if m.liveSteps == nil {
		m.liveSteps = map[string]string{}
	}
	m.liveSteps[prof.ID] = "Starting " + prof.Provider + "..."
	list, _ := m.loadProfilesLocked()
	for i := range list {
		if list[i].ID == prof.ID {
			list[i].Status = "working"
			list[i].LiveStep = m.liveSteps[prof.ID]
			list[i].LastTaskID = rec.ID
			list[i].UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			break
		}
	}
	_ = m.saveProfilesLocked(list)
	m.profileMu.Unlock()
	return rec, nil
}

// ServeAgentProfiles handles /api/demon/agent-profiles routes.
func (m *Manager) ServeAgentProfiles(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/demon/agent-profiles"), "/")
	switch {
	case rest == "" && r.Method == http.MethodGet:
		list, err := m.ListProfiles()
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "profiles": list})

	case (rest == "" || rest == "upsert") && r.Method == http.MethodPost:
		var req AgentProfile
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
			return
		}
		saved, err := m.UpsertProfile(req)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		list, _ := m.ListProfiles()
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "profile": saved, "profiles": list})

	case rest == "remove" && r.Method == http.MethodPost:
		var req struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil || strings.TrimSpace(req.ID) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "id required"})
			return
		}
		if err := m.DeleteProfile(req.ID); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		list, _ := m.ListProfiles()
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "profiles": list})

	default:
		parts := strings.Split(rest, "/")
		id := parts[0]
		sub := ""
		if len(parts) > 1 {
			sub = parts[1]
		}
		switch sub {
		case "":
			p, ok := m.GetProfile(id)
			if !ok {
				writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "agent profile not found"})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"success": true, "profile": p})
		case "mind":
			p, ok := m.GetProfile(id)
			if !ok {
				writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "agent profile not found"})
				return
			}
			if r.Method == http.MethodPost || r.Method == http.MethodPut {
				var req struct {
					Mind string `json:"mind_markdown"`
				}
				if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(&req); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
					return
				}
				p.MindMarkdown = req.Mind
				saved, err := m.UpsertProfile(p)
				if err != nil {
					writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"success": true, "profile": saved, "mind_markdown": saved.MindMarkdown})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"success": true, "id": p.ID, "mind_markdown": p.MindMarkdown})
		case "thread":
			writeJSON(w, http.StatusOK, map[string]any{"success": true, "messages": m.GetThread(id)})
		case "run":
			if r.Method != http.MethodPost {
				writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "POST only"})
				return
			}
			var req struct {
				Prompt string `json:"prompt"`
				From   string `json:"from"`
				Repo   string `json:"repo"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
				return
			}
			rec, err := m.RunAgentProfile(id, req.Prompt, req.From, req.Repo)
			if err != nil {
				writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"success": true, "task": rec, "messages": m.GetThread(id)})
		default:
			writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "unknown agent-profile endpoint"})
		}
	}
}

// ServeTeams handles /api/demon/teams routes.
func (m *Manager) ServeTeams(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/demon/teams"), "/")
	loadTeams := func() []AgentTeam {
		raw, err := os.ReadFile(m.teamsPath())
		if err != nil {
			return []AgentTeam{}
		}
		var out []AgentTeam
		_ = json.Unmarshal(raw, &out)
		if out == nil {
			return []AgentTeam{}
		}
		return out
	}
	saveTeams := func(list []AgentTeam) error {
		if err := os.MkdirAll(filepath.Dir(m.teamsPath()), 0o700); err != nil {
			return err
		}
		raw, _ := json.MarshalIndent(list, "", "  ")
		return os.WriteFile(m.teamsPath(), raw, 0o600)
	}

	switch {
	case rest == "" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "teams": loadTeams()})

	case (rest == "" || rest == "upsert") && r.Method == http.MethodPost:
		var team AgentTeam
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&team); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
			return
		}
		team.Name = strings.TrimSpace(team.Name)
		if team.Name == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "team name required"})
			return
		}
		if team.ID == "" {
			team.ID = "team-" + sanitizeProfileID(team.Name)
		}
		team.CreatedAt = time.Now().UTC().Format(time.RFC3339)

		m.profileMu.Lock()
		list := loadTeams()
		replaced := false
		for i := range list {
			if list[i].ID == team.ID {
				list[i] = team
				replaced = true
				break
			}
		}
		if !replaced {
			list = append(list, team)
		}
		err := saveTeams(list)
		m.profileMu.Unlock()
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "team": team, "teams": list})

	case rest == "remove" && r.Method == http.MethodPost:
		var req struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req)
		m.profileMu.Lock()
		list := loadTeams()
		out := make([]AgentTeam, 0, len(list))
		for _, t := range list {
			if t.ID != strings.TrimSpace(req.ID) {
				out = append(out, t)
			}
		}
		_ = saveTeams(out)
		m.profileMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "teams": out})

	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "unknown teams endpoint"})
	}
}

func (m *Manager) loadToolsConfig() ToolsConfig {
	var cfg ToolsConfig
	if raw, err := os.ReadFile(m.toolsConfigPath()); err == nil {
		_ = json.Unmarshal(raw, &cfg)
	}
	if cfg.KaggleUsername == "" || cfg.KaggleKey == "" {
		if kraw, err := os.ReadFile(filepath.Join(m.HomeDir, ".kaggle", "kaggle.json")); err == nil {
			var kj struct {
				Username string `json:"username"`
				Key      string `json:"key"`
			}
			if json.Unmarshal(kraw, &kj) == nil {
				if cfg.KaggleUsername == "" {
					cfg.KaggleUsername = kj.Username
				}
				if cfg.KaggleKey == "" {
					cfg.KaggleKey = kj.Key
				}
			}
		}
	}
	cfg.KaggleReady = cfg.KaggleUsername != "" && cfg.KaggleKey != ""
	if cfg.KaggleKey != "" {
		if len(cfg.KaggleKey) > 8 {
			cfg.KaggleMasked = cfg.KaggleKey[:4] + "…" + cfg.KaggleKey[len(cfg.KaggleKey)-4:]
		} else {
			cfg.KaggleMasked = "••••"
		}
	}
	return cfg
}

// ServeTools handles /api/demon/tools/ including Kaggle setup and remote notebook execution.
func (m *Manager) ServeTools(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/demon/tools"), "/")
	switch {
	case rest == "" && r.Method == http.MethodGet:
		cfg := m.loadToolsConfig()
		cfg.KaggleKey = "" // never send raw secret over GET
		kagglePath, _ := exec.LookPath("kaggle")
		writeJSON(w, http.StatusOK, map[string]any{
			"success":         true,
			"kaggle":          cfg,
			"kaggle_cli_path": kagglePath,
			"catalog": []map[string]string{
				{"id": "shell", "name": "VM Shell (Full Bash)", "desc": "Execute scripts & commands on GCP VM"},
				{"id": "github", "name": "GitHub Compute & Repos", "desc": "Clone, commit & dispatch GitHub Actions across unlimited repos"},
				{"id": "kaggle", "name": "Kaggle Notebooks & Datasets", "desc": "Run GPU/TPU notebooks & pull datasets via Kaggle API"},
				{"id": "rclone", "name": "5TB Google Drive (rclone)", "desc": "Sync, upload & stream files from/to Drive"},
				{"id": "connectors", "name": "External APIs & Webhooks", "desc": "YouTube, Social & Custom HTTP bridges"},
				{"id": "web", "name": "Web Fetch & Research", "desc": "Fetch docs, URLs and cloud assets"},
			},
		})

	case rest == "kaggle" && r.Method == http.MethodPost:
		var req struct {
			Username string `json:"username"`
			Key      string `json:"key"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
			return
		}
		req.Username = strings.TrimSpace(req.Username)
		req.Key = strings.TrimSpace(req.Key)
		if req.Username == "" || req.Key == "" {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": "kaggle username and key are required"})
			return
		}
		cfg := ToolsConfig{
			KaggleUsername: req.Username,
			KaggleKey:      req.Key,
			KaggleReady:    true,
			UpdatedAt:      time.Now().UTC().Format(time.RFC3339),
		}
		_ = os.MkdirAll(filepath.Dir(m.toolsConfigPath()), 0o700)
		rawCfg, _ := json.MarshalIndent(cfg, "", "  ")
		if err := os.WriteFile(m.toolsConfigPath(), rawCfg, 0o600); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		kDir := filepath.Join(m.HomeDir, ".kaggle")
		_ = os.MkdirAll(kDir, 0o700)
		kRaw, _ := json.MarshalIndent(map[string]string{"username": req.Username, "key": req.Key}, "", "  ")
		_ = os.WriteFile(filepath.Join(kDir, "kaggle.json"), kRaw, 0o600)

		safeCfg := m.loadToolsConfig()
		safeCfg.KaggleKey = ""
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "kaggle": safeCfg})

	case rest == "kaggle/kernels" && r.Method == http.MethodGet:
		cfg := m.loadToolsConfig()
		if !cfg.KaggleReady {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": "configure Kaggle username & key first"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		apiURL := "https://www.kaggle.com/api/v1/kernels/list?mine=true&pageSize=20"
		hreq, _ := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
		creds := base64.StdEncoding.EncodeToString([]byte(cfg.KaggleUsername + ":" + cfg.KaggleKey))
		hreq.Header.Set("Authorization", "Basic "+creds)
		resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(hreq)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if resp.StatusCode >= 400 {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": fmt.Sprintf("Kaggle HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))})
			return
		}
		var kernels any
		_ = json.Unmarshal(body, &kernels)
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "kernels": kernels})

	case rest == "kaggle/run" && r.Method == http.MethodPost:
		cfg := m.loadToolsConfig()
		if !cfg.KaggleReady {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": "configure Kaggle username & key first"})
			return
		}
		var req struct {
			KernelSlug string `json:"kernel_slug"`
			Command    string `json:"command"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req)
		cmdStr := strings.TrimSpace(req.Command)
		if cmdStr == "" && strings.TrimSpace(req.KernelSlug) != "" {
			cmdStr = "kaggle kernels pull " + strings.TrimSpace(req.KernelSlug) + " -p ~/.demon/kaggle_work && cd ~/.demon/kaggle_work && kaggle kernels push -p ."
		}
		if cmdStr == "" {
			cmdStr = "kaggle kernels list --mine"
		}
		rec, err := m.StartTaskWithOpts(TaskOptions{
			Agent:        "shell",
			Prompt:       cmdStr,
			AllowedTools: []string{"shell", "kaggle"},
		})
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "task": rec})

	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "unknown tools endpoint"})
	}
}

// ServeQuotas handles GET /api/demon/quotas for the unified Quota & Failover Dashboard.
func (m *Manager) ServeQuotas(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "GET only"})
		return
	}
	boss := m.GetBossConfig()
	resolvedBoss := m.pickMainAgent(boss)
	resolvedWorker := m.pickWorkerAgent(boss)

	var accounts []pool.PublicAccount
	if m.Pool != nil {
		accounts, _ = m.Pool.List("")
	}
	byProv := map[string][]pool.PublicAccount{}
	for _, a := range accounts {
		byProv[a.Provider] = append(byProv[a.Provider], a)
	}

	opencodeModels := m.detectOpenCodeModels()
	agyModelQuotas := m.fetchAGYModelQuotas()
	agyModels := []string{"gemini-3-flash", "gemini-3-pro", "claude-sonnet-4-5"}
	if len(agyModelQuotas) > 0 {
		agyModels = make([]string, 0, len(agyModelQuotas))
		for _, mq := range agyModelQuotas {
			agyModels = append(agyModels, mq.Name)
		}
	}
	customModels := []string{}
	for _, a := range byProv["custom"] {
		if a.Model != "" {
			customModels = append(customModels, a.Model)
		}
	}

	type provMeta struct {
		id     string
		title  string
		kind   string
		models []string
		note   string
	}
	catalog := []provMeta{
		{"opencode", "OpenCode", "cli+api", opencodeModels, "Free & custom models via OpenCode CLI"},
		{"gemini", "Google Gemini API", "api", []string{"gemini-2.5-flash", "gemini-2.5-pro", "gemini-2.0-flash", "gemini-1.5-pro"}, "Add multiple Gemini API keys to rotate quota"},
		{"openrouter", "OpenRouter API", "api", []string{"deepseek/deepseek-chat-v3-0324:free", "google/gemini-2.5-flash", "anthropic/claude-sonnet-4"}, "OpenRouter zero-RAM direct HTTP API"},
		{"groq", "Groq API", "api", []string{"llama-3.3-70b-versatile", "qwen-qwq-32b", "deepseek-r1-distill-llama-70b"}, "Groq ultra-fast direct HTTP API"},
		{"openai", "OpenAI API", "api", []string{"gpt-4o-mini", "gpt-4o", "o4-mini"}, "Direct OpenAI HTTP API"},
		{"deepseek", "DeepSeek API", "api", []string{"deepseek-chat", "deepseek-reasoner"}, "Direct DeepSeek HTTP API"},
		{"anthropic", "Anthropic API", "api", []string{"claude-sonnet-4-5", "claude-3-5-haiku-latest"}, "Direct Anthropic Messages API"},
		{"agy", "Antigravity (AGY)", "oauth", agyModels, "Live per-model quotas via AGY Hub"},
		{"codex", "Codex (OpenAI)", "oauth+api", []string{"gpt-5.3-codex", "gpt-5.2-codex", "o4-mini"}, "ChatGPT Security device-code toggle OR OpenAI API key"},
		{"dsh", "DeepSeek Harness / API", "cli+api", []string{"deepseek-chat", "deepseek-reasoner"}, "Node v24 auto-managed + DeepSeek API fallback"},
		{"custom", "Custom Compatible APIs", "custom", customModels, "Any OpenAI / Anthropic / Gemini compatible base URL"},
		{"claude", "Claude Code (Optional)", "cli+api", []string{"claude-sonnet-4-5", "claude-opus-4-5"}, "Optional — skipped automatically unless selected"},
		{"shell", "VM Shell (Direct Bash)", "system", []string{"bash"}, "Direct GCP VM bash + GitHub / Kaggle CLI"},
	}

	agentReadiness := map[string]bool{}
	agentSignedIn := map[string]bool{}
	for _, ag := range m.ListAgents() {
		agentReadiness[ag.ID] = ag.Installed
		agentSignedIn[ag.ID] = ag.SignedIn
	}

	out := make([]ProviderQuotaSummary, 0, len(catalog))
	var bossQuota ProviderQuotaSummary
	for _, pm := range catalog {
		accs := byProv[pm.id]
		ready, cooldown := 0, 0
		var earliestReset int64
		var resetAt string
		for _, a := range accs {
			switch a.Status {
			case "ready":
				ready++
			case "cooldown":
				cooldown++
				if a.CooldownLeftSec > 0 && (earliestReset == 0 || a.CooldownLeftSec < earliestReset) {
					earliestReset = a.CooldownLeftSec
					resetAt = a.QuotaResetAt
				}
			}
		}
		installed := agentReadiness[pm.id] || isAPIAgent(pm.id) || ready > 0
		pct := 0.0
		if pm.id == "shell" {
			pct = 100
		} else if pm.id == "agy" && len(agyModelQuotas) > 0 {
			var sum float64
			for _, mq := range agyModelQuotas {
				sum += mq.RemainingPct
				if mq.ResetInSec > 0 && (earliestReset == 0 || mq.ResetInSec < earliestReset) {
					earliestReset = mq.ResetInSec
					resetAt = mq.ResetAt
				}
			}
			pct = sum / float64(len(agyModelQuotas))
		} else if len(accs) > 0 {
			pct = float64(ready) * 100.0 / float64(len(accs))
		} else if agentSignedIn[pm.id] && pm.id != "claude" {
			pct = 100
		} else if agentReadiness[pm.id] && (pm.id == "opencode" || pm.id == "shell") {
			pct = 100
		}

		var modelQuotas []ModelQuotaItem
		if pm.id == "agy" && len(agyModelQuotas) > 0 {
			modelQuotas = agyModelQuotas
		} else {
			modelQuotas = buildProviderModelQuotas(pm.id, pm.models, accs, installed, agentSignedIn[pm.id], pct, earliestReset, resetAt)
		}

		row := ProviderQuotaSummary{
			Provider:         pm.id,
			Title:            pm.title,
			Kind:             pm.kind,
			Installed:        installed,
			ReadyAccounts:    ready,
			TotalAccounts:    len(accs),
			CooldownAccounts: cooldown,
			RemainingPct:     pct,
			ResetInSec:       earliestReset,
			ResetAt:          resetAt,
			Note:             pm.note,
			Models:           pm.models,
			ModelQuotas:      modelQuotas,
			Accounts:         accs,
		}
		out = append(out, row)
		if pm.id == resolvedBoss {
			bossQuota = row
		}
	}

	nextInChain := ""
	nxtQueue := make([]string, 0, len(boss.FailoverChain))
	for _, c := range boss.FailoverChain {
		if c != resolvedBoss {
			if nextInChain == "" {
				nextInChain = c
			}
			nxtQueue = append(nxtQueue, c)
		}
	}

	m.bossLoopMu.Lock()
	lastCheck := ""
	if !m.lastBossCheckAt.IsZero() {
		lastCheck = m.lastBossCheckAt.UTC().Format(time.RFC3339)
	}
	m.bossLoopMu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"success":                    true,
		"boss":                       boss,
		"resolved_boss":              resolvedBoss,
		"resolved_worker":            resolvedWorker,
		"boss_quota":                 bossQuota,
		"next_up":                    nextInChain,
		"nxt_queue":                  nxtQueue,
		"failover_chain":             boss.FailoverChain,
		"boss_loop_enabled":          boss.BossLoopEnabled,
		"boss_check_interval_sec":    boss.CheckIntervalSec,
		"auto_promote_threshold_pct": boss.AutoPromoteThresholdPct,
		"last_boss_check_at":         lastCheck,
		"boss_running":               m.hasActiveBossTask(),
		"providers":                  out,
		"timestamp":                  time.Now().UTC().Format(time.RFC3339),
	})
}

func buildProviderModelQuotas(
	provider string,
	models []string,
	accs []pool.PublicAccount,
	installed, signedIn bool,
	provPct float64,
	resetInSec int64,
	resetAt string,
) []ModelQuotaItem {
	now := time.Now().UTC()
	out := make([]ModelQuotaItem, 0, len(models)+len(accs))
	if len(accs) > 0 && (provider == "gemini" || provider == "custom" || isAPIAgent(provider)) {
		seen := map[string]bool{}
		for _, a := range accs {
			mName := a.Model
			if mName == "" {
				mName = a.Label
			}
			if seen[a.ID+":"+mName] {
				continue
			}
			seen[a.ID+":"+mName] = true
			rem := 100.0
			st := "ready"
			if a.Status == "cooldown" {
				rem = 0
				st = "cooldown"
			}
			out = append(out, ModelQuotaItem{
				ID:           mName,
				Name:         fmt.Sprintf("%s (%s)", mName, a.Label),
				RemainingPct: rem,
				UsedPct:      100 - rem,
				ResetInSec:   a.CooldownLeftSec,
				ResetAt:      a.QuotaResetAt,
				Window:       "pool",
				Status:       st,
				Detail:       fmt.Sprintf("%d ok · %d hits", a.SuccessCount, a.QuotaHits),
			})
		}
		if len(out) > 0 {
			return out
		}
	}
	status := "ready"
	switch {
	case !installed && len(accs) == 0:
		status = "unavailable"
	case len(accs) > 0 && provPct <= 0:
		status = "cooldown"
	case len(accs) == 0 && !signedIn && provider != "opencode" && provider != "shell":
		status = "unavailable"
	case provPct > 0 && provPct <= 15:
		status = "low"
	}
	if status == "unavailable" {
		provPct = 0
	}
	_ = now
	for _, mdl := range models {
		out = append(out, ModelQuotaItem{
			ID:           mdl,
			Name:         mdl,
			RemainingPct: provPct,
			UsedPct:      100 - provPct,
			ResetInSec:   resetInSec,
			ResetAt:      resetAt,
			Window:       "pool",
			Status:       status,
		})
	}
	return out
}

func (m *Manager) fetchAGYModelQuotas() []ModelQuotaItem {
	if m.HubManager == nil || !m.HubManager.Running() || strings.TrimSpace(m.HubManager.HubPort) == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	endpoint := fmt.Sprintf("http://127.0.0.1:%s/exa.language_server_pb.LanguageServerService/GetAvailableModels", strings.TrimSpace(m.HubManager.HubPort))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewBufferString("{}"))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	if csrf := strings.TrimSpace(m.HubManager.CurrentCsrf()); csrf != "" {
		req.Header.Set("x-codeium-csrf-token", csrf)
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil || resp == nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil
	}
	var raw struct {
		ClientModelConfigs []struct {
			Label        string `json:"label"`
			ModelOrAlias struct {
				Model string `json:"model"`
			} `json:"modelOrAlias"`
			QuotaInfo struct {
				RemainingFraction *float64 `json:"remainingFraction"`
				ResetTime         string   `json:"resetTime"`
			} `json:"quotaInfo"`
		} `json:"clientModelConfigs"`
	}
	if json.Unmarshal(body, &raw) != nil || len(raw.ClientModelConfigs) == 0 {
		return nil
	}
	now := time.Now().UTC()
	out := make([]ModelQuotaItem, 0, len(raw.ClientModelConfigs))
	seen := map[string]bool{}
	for _, cfg := range raw.ClientModelConfigs {
		id := strings.TrimSpace(cfg.ModelOrAlias.Model)
		name := strings.TrimSpace(cfg.Label)
		if name == "" {
			name = id
		}
		if id == "" {
			id = name
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		rem := 100.0
		if cfg.QuotaInfo.RemainingFraction != nil {
			rem = *cfg.QuotaInfo.RemainingFraction * 100.0
			if rem < 0 {
				rem = 0
			} else if rem > 100 {
				rem = 100
			}
		}
		var resetSec int64
		if cfg.QuotaInfo.ResetTime != "" {
			if t, perr := time.Parse(time.RFC3339, cfg.QuotaInfo.ResetTime); perr == nil && t.After(now) {
				resetSec = int64(t.Sub(now).Seconds())
			}
		}
		st := "ready"
		if rem <= 0 {
			st = "cooldown"
		} else if rem <= 15 {
			st = "low"
		}
		out = append(out, ModelQuotaItem{
			ID:           id,
			Name:         name,
			RemainingPct: rem,
			UsedPct:      100 - rem,
			ResetInSec:   resetSec,
			ResetAt:      cfg.QuotaInfo.ResetTime,
			Window:       "live",
			Status:       st,
		})
	}
	return out
}

func (m *Manager) detectOpenCodeModels() []string {
	defaults := []string{
		"opencode/big-pickle",
		"opencode/deepseek-v4.1-flash-free",
		"opencode/crux-alpha-free",
		"opencode/mimo-v2.6-flash-free",
		"opencode/nemotron-3.5-super-vl-free",
		"opencode/nemotron-3.5-lightning-free",
		"opencode/muse-ember-1.1-free",
		"opencode/flint-v1.1-free",
		"opencode/hy4-flash-free",
		"opencode/iceman-free",
	}
	m.ocModelsMu.Lock()
	if len(m.ocModelsCache) > 0 && time.Since(m.ocModelsAt) < 30*time.Minute {
		cp := append([]string(nil), m.ocModelsCache...)
		m.ocModelsMu.Unlock()
		return cp
	}
	cached := append([]string(nil), m.ocModelsCache...)
	stale := time.Since(m.ocModelsAt) >= 30*time.Minute
	m.ocModelsMu.Unlock()

	bin, ok := m.resolveBin("opencode")
	if !ok {
		return defaults
	}
	// Never block HTTP status/quota handlers on a cold 250MB CLI spawn when cached/default models exist;
	// refresh asynchronously if idle (activeHeavy == 0) so responses return in <10ms.
	m.ocModelsMu.Lock()
	m.ocModelsAt = time.Now()
	if len(m.ocModelsCache) == 0 {
		m.ocModelsCache = append([]string(nil), defaults...)
	}
	m.ocModelsMu.Unlock()
	if stale {
		go func(opBin string) {
			m.activeMu.Lock()
			busy := m.activeHeavy > 0
			m.activeMu.Unlock()
			if busy {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, opBin, "models").Output()
			if err != nil {
				return
			}
			var models []string
			seen := map[string]bool{}
			for _, line := range bytes.Split(out, []byte{'\n'}) {
				s := strings.TrimSpace(string(line))
				if s != "" && strings.Contains(s, "/") && !seen[s] {
					seen[s] = true
					models = append(models, s)
				}
			}
			if len(models) > 0 {
				m.ocModelsMu.Lock()
				m.ocModelsCache = models
				m.ocModelsAt = time.Now()
				m.ocModelsMu.Unlock()
			}
		}(bin)
	}
	if len(cached) > 0 {
		return cached
	}
	return defaults
}
