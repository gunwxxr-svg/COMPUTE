package orchestrator

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// BossConfig controls which AI agent acts as DEAMON's Main Boss, failover policy, and concurrency.
type BossConfig struct {
	BossAgent         string `json:"boss_agent"`                    // auto | opencode | agy | claude | codex | dsh | shell
	BossModel         string `json:"boss_model,omitempty"`          // optional model override
	AutoFailover      bool   `json:"auto_failover"`                 // switch account & retry on 429/quota
	CooldownMinutes   int    `json:"cooldown_minutes"`              // minutes before retrying exhausted account
	MaxFailovers      int    `json:"max_failovers"`                 // max account switches per task
	MaxParallel       int    `json:"max_parallel"`                  // max concurrent heavy subagent processes
	AutonomousMission string `json:"autonomous_mission,omitempty"`  // standing 24/7 mission context
}

// Schedule defines a persistent recurring 24/7 job executed automatically by DEAMON.
type Schedule struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Agent           string `json:"agent"` // main or specific subagent
	Prompt          string `json:"prompt"`
	Repo            string `json:"repo,omitempty"`
	AccountID       string `json:"account_id,omitempty"`
	IntervalMinutes int    `json:"interval_minutes"`
	Enabled         bool   `json:"enabled"`
	LastRunAt       string `json:"last_run_at,omitempty"`
	NextRunAt       string `json:"next_run_at,omitempty"`
	LastTaskID      string `json:"last_task_id,omitempty"`
	RunCount        int    `json:"run_count"`
}

func defaultBossConfig() BossConfig {
	return BossConfig{
		BossAgent:       "auto",
		AutoFailover:    true,
		CooldownMinutes: 15,
		MaxFailovers:    6,
		MaxParallel:     3,
	}
}

func (m *Manager) bossConfigPath() string {
	return filepath.Join(m.HomeDir, ".demon", "boss_config.json")
}

func (m *Manager) schedulesPath() string {
	return filepath.Join(m.HomeDir, ".demon", "schedules.json")
}

// GetBossConfig loads persisted Boss settings (falling back to safe defaults).
func (m *Manager) GetBossConfig() BossConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loadBossLocked()
}

func (m *Manager) loadBossLocked() BossConfig {
	cfg := defaultBossConfig()
	raw, err := os.ReadFile(m.bossConfigPath())
	if err != nil {
		return cfg
	}
	_ = json.Unmarshal(raw, &cfg)
	if cfg.BossAgent == "" {
		cfg.BossAgent = "auto"
	}
	if cfg.CooldownMinutes <= 0 {
		cfg.CooldownMinutes = 15
	}
	if cfg.MaxFailovers <= 0 {
		cfg.MaxFailovers = 6
	}
	if cfg.MaxParallel <= 0 {
		cfg.MaxParallel = 3
	}
	return cfg
}

// SetBossConfig validates and persists Main Boss preferences and updates parallel slots.
func (m *Manager) SetBossConfig(in BossConfig) (BossConfig, error) {
	in.BossAgent = strings.ToLower(strings.TrimSpace(in.BossAgent))
	if in.BossAgent == "" || in.BossAgent == "main" {
		in.BossAgent = "auto"
	}
	switch in.BossAgent {
	case "auto", "opencode", "agy", "claude", "codex", "dsh", "shell":
	default:
		return BossConfig{}, fmt.Errorf("invalid boss_agent %q", in.BossAgent)
	}
	if in.CooldownMinutes <= 0 {
		in.CooldownMinutes = 15
	}
	if in.MaxFailovers <= 0 {
		in.MaxFailovers = 6
	}
	if in.MaxParallel <= 0 {
		in.MaxParallel = 3
	}
	if in.MaxParallel > 12 {
		in.MaxParallel = 12
	}

	m.mu.Lock()
	if err := os.MkdirAll(filepath.Dir(m.bossConfigPath()), 0o700); err != nil {
		m.mu.Unlock()
		return BossConfig{}, err
	}
	raw, _ := json.MarshalIndent(in, "", "  ")
	if err := os.WriteFile(m.bossConfigPath(), raw, 0o600); err != nil {
		m.mu.Unlock()
		return BossConfig{}, err
	}
	m.bossCfg = in
	m.mu.Unlock()

	if m.Logs != nil {
		m.Logs.Emit("INFO", "boss", "", fmt.Sprintf("Main Boss set to %q (model=%q, auto_failover=%v, max_parallel=%d)",
			in.BossAgent, in.BossModel, in.AutoFailover, in.MaxParallel))
	}
	if m.SelfAware != nil {
		_, _ = m.SelfAware.SyncFile()
	}
	return in, nil
}

// LoadSchedules reads saved recurring schedules from disk.
func (m *Manager) LoadSchedules() ([]Schedule, error) {
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	return m.loadSchedulesLocked()
}

func (m *Manager) loadSchedulesLocked() ([]Schedule, error) {
	raw, err := os.ReadFile(m.schedulesPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, nil
	}
	var list []Schedule
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	return list, nil
}

func (m *Manager) saveSchedulesLocked(list []Schedule) error {
	p := m.schedulesPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, raw, 0o600)
}

// UpsertSchedule creates or updates a recurring 24/7 autonomous job.
func (m *Manager) UpsertSchedule(s Schedule) (Schedule, error) {
	s.Name = strings.TrimSpace(s.Name)
	s.Prompt = strings.TrimSpace(s.Prompt)
	s.Agent = strings.ToLower(strings.TrimSpace(s.Agent))
	if s.Agent == "" {
		s.Agent = "main"
	}
	if s.Prompt == "" {
		return Schedule{}, fmt.Errorf("schedule prompt cannot be empty")
	}
	if s.Name == "" {
		s.Name = "Autonomous Job"
	}
	if s.IntervalMinutes < 1 {
		s.IntervalMinutes = 60
	}
	if s.ID == "" {
		s.ID = "sched-" + uuid.NewString()[:8]
	}
	if s.Enabled && s.NextRunAt == "" {
		s.NextRunAt = m.nowFn().UTC().Add(time.Duration(s.IntervalMinutes) * time.Minute).Format(time.RFC3339)
	}

	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	list, err := m.loadSchedulesLocked()
	if err != nil {
		return Schedule{}, err
	}
	replaced := false
	for i := range list {
		if list[i].ID == s.ID {
			if s.LastRunAt == "" {
				s.LastRunAt = list[i].LastRunAt
			}
			if s.LastTaskID == "" {
				s.LastTaskID = list[i].LastTaskID
			}
			if s.RunCount == 0 {
				s.RunCount = list[i].RunCount
			}
			list[i] = s
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, s)
	}
	if err := m.saveSchedulesLocked(list); err != nil {
		return Schedule{}, err
	}
	if m.Logs != nil {
		m.Logs.Emit("INFO", "scheduler", "", fmt.Sprintf("Saved 24/7 schedule %s (%s every %dm, enabled=%v)", s.ID, s.Agent, s.IntervalMinutes, s.Enabled))
	}
	return s, nil
}

// RemoveSchedule deletes a recurring job by ID.
func (m *Manager) RemoveSchedule(id string) error {
	id = strings.TrimSpace(id)
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	list, err := m.loadSchedulesLocked()
	if err != nil {
		return err
	}
	var out []Schedule
	found := false
	for _, s := range list {
		if s.ID == id {
			found = true
			continue
		}
		out = append(out, s)
	}
	if !found {
		return fmt.Errorf("schedule %q not found", id)
	}
	return m.saveSchedulesLocked(out)
}

// RunScheduleNow executes a saved schedule immediately and advances NextRunAt.
func (m *Manager) RunScheduleNow(id string) (*TaskRecord, error) {
	m.schedMu.Lock()
	list, err := m.loadSchedulesLocked()
	if err != nil {
		m.schedMu.Unlock()
		return nil, err
	}
	idx := -1
	for i := range list {
		if list[i].ID == id {
			idx = i
			break
		}
	}
	if idx == -1 {
		m.schedMu.Unlock()
		return nil, fmt.Errorf("schedule %q not found", id)
	}
	target := list[idx]
	m.schedMu.Unlock()

	rec, err := m.StartTaskWithOpts(TaskOptions{
		Agent:     target.Agent,
		Prompt:    target.Prompt,
		Repo:      target.Repo,
		AccountID: target.AccountID,
	})
	if err != nil {
		return nil, err
	}

	now := m.nowFn().UTC()
	m.schedMu.Lock()
	list, _ = m.loadSchedulesLocked()
	for i := range list {
		if list[i].ID == target.ID {
			list[i].LastRunAt = now.Format(time.RFC3339)
			list[i].NextRunAt = now.Add(time.Duration(list[i].IntervalMinutes) * time.Minute).Format(time.RFC3339)
			list[i].LastTaskID = rec.ID
			list[i].RunCount++
			break
		}
	}
	_ = m.saveSchedulesLocked(list)
	m.schedMu.Unlock()

	if m.Logs != nil {
		m.Logs.Emit("INFO", "scheduler", rec.ID, fmt.Sprintf("Triggered schedule %q (%s)", target.Name, target.ID))
	}
	return rec, nil
}

// CheckSchedulesOnce evaluates due enabled schedules and launches them.
func (m *Manager) CheckSchedulesOnce() int {
	m.schedMu.Lock()
	list, err := m.loadSchedulesLocked()
	m.schedMu.Unlock()
	if err != nil || len(list) == 0 {
		return 0
	}
	now := m.nowFn().UTC()
	launched := 0
	for _, s := range list {
		if !s.Enabled {
			continue
		}
		if s.NextRunAt != "" {
			t, perr := time.Parse(time.RFC3339, s.NextRunAt)
			if perr == nil && now.Before(t) {
				continue
			}
		}
		if _, err := m.RunScheduleNow(s.ID); err == nil {
			launched++
		}
	}
	return launched
}

// StartScheduler starts the 24/7 background ticker checking due schedules every 15 seconds.
func (m *Manager) StartScheduler() func() {
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				m.CheckSchedulesOnce()
			}
		}
	}()
	return func() {
		select {
		case <-stop:
		default:
			close(stop)
		}
	}
}

func (m *Manager) restoreSavedTasks() {
	dir := filepath.Join(m.HomeDir, ".demon", "tasks")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var loaded []*TaskRecord
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join(dir, ent.Name()))
		if rerr != nil {
			continue
		}
		var rec TaskRecord
		if json.Unmarshal(raw, &rec) == nil && rec.ID != "" {
			if rec.Status == "running" || rec.Status == "queued" {
				rec.Status = "interrupted"
				rec.FinishedAt = time.Now().UTC().Format(time.RFC3339)
				if upd, merr := json.MarshalIndent(&rec, "", "  "); merr == nil {
					_ = os.WriteFile(filepath.Join(dir, ent.Name()), upd, 0o600)
				}
			}
			loaded = append(loaded, &rec)
		}
	}
	sort.SliceStable(loaded, func(i, j int) bool { return loaded[i].StartedAt > loaded[j].StartedAt })
	if len(loaded) > 50 {
		loaded = loaded[:50]
	}
	m.mu.Lock()
	for _, rec := range loaded {
		m.tasks[rec.ID] = rec
		m.order = append(m.order, rec.ID)
	}
	m.mu.Unlock()
}

// ServeBoss handles GET/POST /api/demon/boss.
func (m *Manager) ServeBoss(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"success": true,
			"boss":    m.GetBossConfig(),
			"agents":  m.ListAgents(),
		})
	case http.MethodPost:
		var req struct {
			BossAgent         string `json:"boss_agent"`
			BossModel         string `json:"boss_model"`
			AutoFailover      *bool  `json:"auto_failover"`
			CooldownMinutes   int    `json:"cooldown_minutes"`
			MaxFailovers      int    `json:"max_failovers"`
			MaxParallel       int    `json:"max_parallel"`
			AutonomousMission string `json:"autonomous_mission"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
			return
		}
		cur := m.GetBossConfig()
		if req.BossAgent != "" {
			cur.BossAgent = req.BossAgent
		}
		cur.BossModel = strings.TrimSpace(req.BossModel)
		if req.AutoFailover != nil {
			cur.AutoFailover = *req.AutoFailover
		}
		if req.CooldownMinutes > 0 {
			cur.CooldownMinutes = req.CooldownMinutes
		}
		if req.MaxFailovers > 0 {
			cur.MaxFailovers = req.MaxFailovers
		}
		if req.MaxParallel > 0 {
			cur.MaxParallel = req.MaxParallel
		}
		cur.AutonomousMission = strings.TrimSpace(req.AutonomousMission)
		updated, err := m.SetBossConfig(cur)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"success": true,
			"boss":    updated,
			"agents":  m.ListAgents(),
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "GET/POST only"})
	}
}

// ServeSchedules handles /api/demon/schedules routes.
func (m *Manager) ServeSchedules(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/demon/schedules"), "/")
	switch {
	case rest == "" && r.Method == http.MethodGet:
		list, err := m.LoadSchedules()
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "schedules": list})

	case (rest == "" || rest == "upsert") && r.Method == http.MethodPost:
		var req struct {
			Schedule
			EnabledPtr *bool `json:"enabled"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
			return
		}
		if req.EnabledPtr == nil {
			req.Schedule.Enabled = true
		} else {
			req.Schedule.Enabled = *req.EnabledPtr
		}
		saved, err := m.UpsertSchedule(req.Schedule)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		list, _ := m.LoadSchedules()
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "schedule": saved, "schedules": list})

	case rest == "run" && r.Method == http.MethodPost:
		var req struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil || strings.TrimSpace(req.ID) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "id required"})
			return
		}
		rec, err := m.RunScheduleNow(strings.TrimSpace(req.ID))
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "task": rec})

	case rest == "remove" && r.Method == http.MethodPost:
		var req struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil || strings.TrimSpace(req.ID) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "id required"})
			return
		}
		if err := m.RemoveSchedule(req.ID); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		list, _ := m.LoadSchedules()
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "schedules": list})

	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "unknown schedules endpoint"})
	}
}
