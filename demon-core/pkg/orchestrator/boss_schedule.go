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

// BossConfig controls which AI agent acts as DEAMON's Main Boss, Small Worker Subagent, ordered failover chain, and concurrency.
type BossConfig struct {
	BossAgent               string   `json:"boss_agent"`                             // auto | opencode | gemini | agy | codex | dsh | claude | custom | shell
	BossModel               string   `json:"boss_model,omitempty"`                   // optional model override for Boss
	WorkerAgent             string   `json:"worker_agent,omitempty"`                 // auto | opencode | gemini | codex | agy | dsh | custom | shell
	WorkerModel             string   `json:"worker_model,omitempty"`                 // optional model override for small workers
	FailoverChain           []string `json:"failover_chain,omitempty"`               // ordered Current -> NXT -> NXT promotion queue
	CheckIntervalSec        int      `json:"check_interval_sec,omitempty"`           // proactive agent loop interval in seconds (default 15)
	BossLoopEnabled         bool     `json:"boss_loop_enabled"`                      // 15s autonomous Boss check loop
	AutoPromoteThresholdPct float64  `json:"auto_promote_threshold_pct,omitempty"`   // promote NXT Boss when quota <= threshold (default 10%)
	AutoFailover            bool     `json:"auto_failover"`                          // switch account & retry on 429/quota
	CooldownMinutes         int      `json:"cooldown_minutes"`                       // minutes before retrying exhausted account
	MaxFailovers            int      `json:"max_failovers"`                          // max account switches per task
	MaxParallel             int      `json:"max_parallel"`                           // max concurrent heavy subagent processes
	AutonomousMission       string   `json:"autonomous_mission,omitempty"`           // standing 24/7 mission context
}

// Schedule defines a persistent 24/7 autonomous job executed automatically by DEAMON
// either on an interval, daily clock time (e.g. "09:00" IST), weekly weekdays, or once at a timestamp.
type Schedule struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Agent           string   `json:"agent"` // main, small, or agent profile ID / backend
	Prompt          string   `json:"prompt"`
	Repo            string   `json:"repo,omitempty"`
	AccountID       string   `json:"account_id,omitempty"`
	ScheduleType    string   `json:"schedule_type,omitempty"` // daily | weekly | one_time | interval
	DaysOfWeek      []string `json:"days_of_week,omitempty"`  // Mon..Sun for weekly schedules
	IntervalMinutes int      `json:"interval_minutes"`
	AtTime          string   `json:"at_time,omitempty"`       // HH:MM in Timezone (e.g. "09:00")
	Timezone        string   `json:"timezone,omitempty"`      // IANA TZ (default Asia/Kolkata)
	RunAt           string   `json:"run_at,omitempty"`        // One-shot RFC3339 timestamp
	LastRunDate     string   `json:"last_run_date,omitempty"` // YYYY-MM-DD in Timezone
	Continuous      bool     `json:"continuous,omitempty"`    // High-frequency idle avoidance mode
	OneShot         bool     `json:"one_shot,omitempty"`      // Disable automatically after execution
	Enabled         bool     `json:"enabled"`
	LastRunAt       string   `json:"last_run_at,omitempty"`
	NextRunAt       string   `json:"next_run_at,omitempty"`
	LastTaskID      string   `json:"last_task_id,omitempty"`
	RunCount        int      `json:"run_count"`
}

// Report captures persistent status updates from Boss and Subagent workers.
type Report struct {
	ID        string `json:"id"`
	TaskID    string `json:"task_id,omitempty"`
	Agent     string `json:"agent"`
	Role      string `json:"role,omitempty"`
	Status    string `json:"status"`
	Summary   string `json:"summary"`
	CreatedAt string `json:"created_at"`
}

func defaultFailoverChain() []string {
	return []string{"opencode", "gemini", "agy", "codex", "dsh"}
}

func cleanFailoverChain(chain []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, raw := range chain {
		id := strings.ToLower(strings.TrimSpace(raw))
		switch id {
		case "opencode", "gemini", "agy", "codex", "dsh", "claude", "custom", "shell":
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	if len(out) == 0 {
		return defaultFailoverChain()
	}
	return out
}

func defaultBossConfig() BossConfig {
	return BossConfig{
		BossAgent:               "auto",
		WorkerAgent:             "auto",
		FailoverChain:           defaultFailoverChain(),
		CheckIntervalSec:        15,
		BossLoopEnabled:         true,
		AutoPromoteThresholdPct: 10,
		AutoFailover:            true,
		CooldownMinutes:         15,
		MaxFailovers:            6,
		MaxParallel:             3,
		AutonomousMission:       "Continuously audit repos, projects, Google Drive sync, schedules, subagents & quotas; execute safe self-improvements and proactively ask X actionable questions ([ASK X]) with concrete next steps even when X is idle.",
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
	var rawMap map[string]any
	if json.Unmarshal(raw, &rawMap) == nil {
		if _, hasLoop := rawMap["boss_loop_enabled"]; !hasLoop {
			cfg.BossLoopEnabled = true
		}
	}
	if cfg.BossAgent == "" {
		cfg.BossAgent = "auto"
	}
	if cfg.WorkerAgent == "" {
		cfg.WorkerAgent = "auto"
	}
	cfg.FailoverChain = cleanFailoverChain(cfg.FailoverChain)
	if cfg.CheckIntervalSec <= 0 {
		cfg.CheckIntervalSec = 15
	}
	if cfg.AutoPromoteThresholdPct <= 0 {
		cfg.AutoPromoteThresholdPct = 10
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

// SetBossConfig validates and persists Main Boss + Worker Subagent preferences and updates parallel slots.
func (m *Manager) SetBossConfig(in BossConfig) (BossConfig, error) {
	in.BossAgent = strings.ToLower(strings.TrimSpace(in.BossAgent))
	if in.BossAgent == "" || in.BossAgent == "main" {
		in.BossAgent = "auto"
	}
	switch in.BossAgent {
	case "auto", "opencode", "gemini", "agy", "claude", "codex", "dsh", "custom", "shell":
	default:
		return BossConfig{}, fmt.Errorf("invalid boss_agent %q", in.BossAgent)
	}
	in.WorkerAgent = strings.ToLower(strings.TrimSpace(in.WorkerAgent))
	if in.WorkerAgent == "" || in.WorkerAgent == "small" || in.WorkerAgent == "worker" {
		in.WorkerAgent = "auto"
	}
	switch in.WorkerAgent {
	case "auto", "opencode", "gemini", "agy", "claude", "codex", "dsh", "custom", "shell":
	default:
		return BossConfig{}, fmt.Errorf("invalid worker_agent %q", in.WorkerAgent)
	}
	in.FailoverChain = cleanFailoverChain(in.FailoverChain)
	if in.CheckIntervalSec <= 0 {
		in.CheckIntervalSec = 15
	}
	if in.AutoPromoteThresholdPct <= 0 {
		in.AutoPromoteThresholdPct = 10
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
		m.Logs.Emit("INFO", "boss", "", fmt.Sprintf("Main Boss=%q Worker=%q (model=%q, auto_failover=%v, max_parallel=%d)",
			in.BossAgent, in.WorkerAgent, in.BossModel, in.AutoFailover, in.MaxParallel))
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

func loadScheduleTZ(tz string) *time.Location {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		tz = "Asia/Kolkata"
	}
	if strings.EqualFold(tz, "UTC") {
		return time.UTC
	}
	if loc, err := time.LoadLocation(tz); err == nil {
		return loc
	}
	if strings.EqualFold(tz, "Asia/Kolkata") || strings.EqualFold(tz, "IST") {
		return time.FixedZone("IST", 5*3600+30*60)
	}
	return time.FixedZone("IST", 5*3600+30*60)
}

func parseAtTime(at string) (int, int, error) {
	at = strings.TrimSpace(at)
	parts := strings.Split(at, ":")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("at_time must be HH:MM (24-hour)")
	}
	var hh, mm int
	if _, err := fmt.Sscanf(at, "%d:%d", &hh, &mm); err != nil {
		return 0, 0, fmt.Errorf("invalid at_time %q: %w", at, err)
	}
	if hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, 0, fmt.Errorf("at_time %q out of range (00:00..23:59)", at)
	}
	return hh, mm, nil
}

func weekdaySet(days []string) map[time.Weekday]bool {
	out := map[time.Weekday]bool{}
	for _, d := range days {
		switch strings.ToLower(strings.TrimSpace(d)) {
		case "sun", "sunday":
			out[time.Sunday] = true
		case "mon", "monday":
			out[time.Monday] = true
		case "tue", "tues", "tuesday":
			out[time.Tuesday] = true
		case "wed", "wednesday":
			out[time.Wednesday] = true
		case "thu", "thur", "thurs", "thursday":
			out[time.Thursday] = true
		case "fri", "friday":
			out[time.Friday] = true
		case "sat", "saturday":
			out[time.Saturday] = true
		}
	}
	return out
}

func computeNextRun(s Schedule, now time.Time) (string, Schedule, error) {
	s.AtTime = strings.TrimSpace(s.AtTime)
	s.RunAt = strings.TrimSpace(s.RunAt)
	s.ScheduleType = strings.ToLower(strings.TrimSpace(s.ScheduleType))
	if strings.TrimSpace(s.Timezone) == "" {
		s.Timezone = "Asia/Kolkata"
	}
	loc := loadScheduleTZ(s.Timezone)

	if s.RunAt != "" {
		t, err := time.Parse(time.RFC3339, s.RunAt)
		if err != nil {
			return "", s, fmt.Errorf("run_at must be RFC3339: %w", err)
		}
		s.OneShot = true
		s.ScheduleType = "one_time"
		if !s.Enabled {
			return "", s, nil
		}
		return t.UTC().Format(time.RFC3339), s, nil
	}

	if len(s.DaysOfWeek) > 0 || s.ScheduleType == "weekly" {
		s.ScheduleType = "weekly"
		hh, mm := 9, 0
		if s.AtTime != "" {
			var err error
			hh, mm, err = parseAtTime(s.AtTime)
			if err != nil {
				return "", s, err
			}
		}
		s.AtTime = fmt.Sprintf("%02d:%02d", hh, mm)
		if len(s.DaysOfWeek) == 0 {
			s.DaysOfWeek = []string{now.In(loc).Weekday().String()[:3]}
		}
		if !s.Enabled {
			return "", s, nil
		}
		allowed := weekdaySet(s.DaysOfWeek)
		nowLoc := now.In(loc)
		today := nowLoc.Format("2006-01-02")
		for offset := 0; offset <= 7; offset++ {
			cand := time.Date(nowLoc.Year(), nowLoc.Month(), nowLoc.Day()+offset, hh, mm, 0, 0, loc)
			if !allowed[cand.Weekday()] {
				continue
			}
			if !cand.After(nowLoc) || (offset == 0 && s.LastRunDate == today) {
				continue
			}
			return cand.UTC().Format(time.RFC3339), s, nil
		}
		return now.UTC().AddDate(0, 0, 7).Format(time.RFC3339), s, nil
	}

	if s.AtTime != "" {
		hh, mm, err := parseAtTime(s.AtTime)
		if err != nil {
			return "", s, err
		}
		s.AtTime = fmt.Sprintf("%02d:%02d", hh, mm)
		if s.OneShot {
			s.ScheduleType = "one_time"
		} else {
			s.ScheduleType = "daily"
		}
		if !s.Enabled {
			return "", s, nil
		}
		nowLoc := now.In(loc)
		cand := time.Date(nowLoc.Year(), nowLoc.Month(), nowLoc.Day(), hh, mm, 0, 0, loc)
		today := nowLoc.Format("2006-01-02")
		if !cand.After(nowLoc) || s.LastRunDate == today {
			cand = cand.AddDate(0, 0, 1)
		}
		return cand.UTC().Format(time.RFC3339), s, nil
	}

	if s.IntervalMinutes < 1 {
		if s.Continuous {
			s.IntervalMinutes = 1
		} else {
			s.IntervalMinutes = 60
		}
	}
	if s.ScheduleType == "" {
		if s.OneShot {
			s.ScheduleType = "one_time"
		} else {
			s.ScheduleType = "daily"
		}
	}
	if !s.Enabled {
		return "", s, nil
	}
	return now.UTC().Add(time.Duration(s.IntervalMinutes) * time.Minute).Format(time.RFC3339), s, nil
}

// UpsertSchedule creates or updates a recurring or clock-time 24/7 autonomous job.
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
		if s.AtTime != "" {
			s.Name = "Daily " + strings.TrimSpace(s.AtTime)
		} else {
			s.Name = "Autonomous Job"
		}
	}
	if s.ID == "" {
		s.ID = "sched-" + uuid.NewString()[:8]
	}

	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	list, err := m.loadSchedulesLocked()
	if err != nil {
		return Schedule{}, err
	}
	existingIdx := -1
	for i := range list {
		if list[i].ID == s.ID {
			existingIdx = i
			if s.LastRunAt == "" {
				s.LastRunAt = list[i].LastRunAt
			}
			if s.LastRunDate == "" {
				s.LastRunDate = list[i].LastRunDate
			}
			if s.LastTaskID == "" {
				s.LastTaskID = list[i].LastTaskID
			}
			if s.RunCount == 0 {
				s.RunCount = list[i].RunCount
			}
			break
		}
	}

	if s.Enabled && (s.NextRunAt == "" || s.AtTime != "" || s.RunAt != "" || existingIdx == -1) {
		// Preserve explicitly backdated NextRunAt only on updates for interval schedules.
		keepExplicit := existingIdx >= 0 && s.AtTime == "" && s.RunAt == "" && s.NextRunAt != ""
		if !keepExplicit {
			next, normalized, cerr := computeNextRun(s, m.nowFn().UTC())
			if cerr != nil {
				return Schedule{}, cerr
			}
			s = normalized
			s.NextRunAt = next
		}
	} else if !s.Enabled {
		_, s, _ = computeNextRun(s, m.nowFn().UTC())
	} else if s.IntervalMinutes < 1 {
		s.IntervalMinutes = 60
	}

	if existingIdx >= 0 {
		list[existingIdx] = s
	} else {
		list = append(list, s)
	}
	if err := m.saveSchedulesLocked(list); err != nil {
		return Schedule{}, err
	}
	if m.Logs != nil {
		desc := fmt.Sprintf("every %dm", s.IntervalMinutes)
		if s.AtTime != "" {
			desc = fmt.Sprintf("at %s %s", s.AtTime, s.Timezone)
		} else if s.RunAt != "" {
			desc = "once at " + s.RunAt
		}
		m.Logs.Emit("INFO", "scheduler", "", fmt.Sprintf("Saved 24/7 schedule %s (%s %s, enabled=%v)", s.ID, s.Agent, desc, s.Enabled))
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
			loc := loadScheduleTZ(list[i].Timezone)
			list[i].LastRunAt = now.Format(time.RFC3339)
			list[i].LastRunDate = now.In(loc).Format("2006-01-02")
			list[i].LastTaskID = rec.ID
			list[i].RunCount++
			if list[i].OneShot {
				list[i].Enabled = false
				list[i].NextRunAt = ""
			} else if next, norm, cerr := computeNextRun(list[i], now); cerr == nil {
				list[i] = norm
				list[i].NextRunAt = next
			}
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

// StartScheduler starts the 24/7 background ticker checking due schedules and the 15s Top Boss loop.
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
				m.CheckBossLoopOnce()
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

func (m *Manager) hasActiveBossTask() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rec := range m.tasks {
		rec.mu.Lock()
		active := (rec.Status == "running" || rec.Status == "queued") && (rec.Role == "boss" || strings.EqualFold(rec.ProfileID, "deamon-boss"))
		rec.mu.Unlock()
		if active {
			return true
		}
	}
	return false
}

// CheckBossLoopOnce runs on the Top Boss interval (default 15s) to:
// 1. Proactively promote the next healthy provider in FailoverChain before active Boss quota runs out.
// 2. Wake DEAMON Top Boss when subagents report new results/errors or a standing 24/7 AutonomousMission is active.
func (m *Manager) CheckBossLoopOnce() bool {
	boss := m.GetBossConfig()
	interval := boss.CheckIntervalSec
	if interval < 10 {
		interval = 15
	}
	now := m.nowFn().UTC()

	m.bossLoopMu.Lock()
	if !m.lastBossCheckAt.IsZero() && now.Sub(m.lastBossCheckAt) < time.Duration(interval)*time.Second {
		m.bossLoopMu.Unlock()
		return false
	}
	m.lastBossCheckAt = now
	subagentChanged := m.lastSubagentEventAt.After(m.lastBossWakeAt)
	m.bossLoopMu.Unlock()

	if boss.AutoFailover {
		m.checkProactiveBossFailover(boss)
		boss = m.GetBossConfig()
	}

	if !boss.BossLoopEnabled || m.hasActiveBossTask() {
		return false
	}
	mission := strings.TrimSpace(boss.AutonomousMission)
	if mission == "" && !subagentChanged {
		return false
	}

	m.bossLoopMu.Lock()
	proactiveCadence := 3 * time.Minute
	if nextUnix := m.bossNextWakeUnix.Load(); nextUnix > 0 && now.Unix() < nextUnix && !subagentChanged {
		m.bossLoopMu.Unlock()
		return false
	}
	if mission != "" && !subagentChanged && !m.lastBossWakeAt.IsZero() && now.Sub(m.lastBossWakeAt) < proactiveCadence {
		m.bossLoopMu.Unlock()
		return false
	}
	m.lastBossWakeAt = now
	m.bossLoopMu.Unlock()

	profiles, _ := m.ListProfiles()
	var subSummary []string
	for _, p := range profiles {
		if p.IsTopBoss {
			continue
		}
		parentNote := ""
		if p.ParentID != "" {
			parentNote = ", parent=" + p.ParentID
		}
		line := fmt.Sprintf("- %s (%s, %s/%s%s): status=%s", p.Name, p.ID, p.Provider, p.Model, parentNote, p.Status)
		if p.LiveStep != "" {
			line += " | step=" + p.LiveStep
		}
		if p.LastSummary != "" {
			line += " | last=" + p.LastSummary
		}
		subSummary = append(subSummary, line)
	}
	var prompt strings.Builder
	prompt.WriteString("[24/7 PROACTIVE BOSS PULSE] Inspect active projects, Google Drive sync, subagents, schedules, and quotas. ")
	if subagentChanged {
		prompt.WriteString("A subagent recently updated/finished — review its output, improve or assign the next step, and report concisely to X. ")
	} else {
		prompt.WriteString("Even though X hasn't sent a new prompt, check what can be improved/automated across X's server, Drive, & projects, run safe upgrades via subagents, and ask X 1-2 smart actionable questions prefixed with `[ASK X]` so X stays ahead. ")
	}
	if mission != "" {
		prompt.WriteString("Standing 24/7 Mission: " + mission + ". ")
	}
	if len(subSummary) > 0 {
		prompt.WriteString("\nActive Subagents:\n" + strings.Join(subSummary, "\n"))
	} else {
		prompt.WriteString("\nNo subagents deployed yet — spawn subagents via `$DEMON_BIN --ctl agent-create` if helpful for X's workspace & goals.")
	}
	_, err := m.RunAgentProfile("deamon-boss", prompt.String(), "system", "")
	return err == nil
}

func (m *Manager) checkProactiveBossFailover(boss BossConfig) {
	resolved := m.pickMainAgent(boss)
	if m.Pool == nil || resolved == "shell" {
		return
	}
	summary := m.Pool.Summary()
	st, exists := summary[resolved]
	if !exists || st["total"] == 0 {
		return
	}
	pct := float64(st["ready"]) * 100.0 / float64(st["total"])
	thresh := boss.AutoPromoteThresholdPct
	if thresh <= 0 {
		thresh = 10
	}
	if st["ready"] > 0 && pct > thresh {
		return
	}
	next := m.nextChainAgent(resolved, map[string]bool{resolved: true}, boss.FailoverChain)
	if next == "" {
		return
	}
	boss.BossAgent = next
	boss.BossModel = ""
	if _, err := m.SetBossConfig(boss); err == nil {
		msg := fmt.Sprintf("Proactive Boss failover: %s quota at %.0f%% -> promoted %s", resolved, pct, next)
		if m.Logs != nil {
			m.Logs.Emit("FAILOVER", "boss", "", msg)
		}
		_, _ = m.AddReport(Report{Agent: next, Role: "boss", Status: "failover", Summary: msg})
		m.AppendThreadMessage("deamon-boss", ThreadMessage{From: "system", Content: msg, Status: "failover"})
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
		cfg := m.GetBossConfig()
		writeJSON(w, http.StatusOK, map[string]any{
			"success":         true,
			"boss":            cfg,
			"resolved_boss":   m.pickMainAgent(cfg),
			"resolved_worker": m.pickWorkerAgent(cfg),
			"agents":          m.ListAgents(),
		})
	case http.MethodPost:
		var req struct {
			BossAgent               string   `json:"boss_agent"`
			BossModel               string   `json:"boss_model"`
			WorkerAgent             string   `json:"worker_agent"`
			WorkerModel             string   `json:"worker_model"`
			FailoverChain           []string `json:"failover_chain"`
			CheckIntervalSec        int      `json:"check_interval_sec"`
			BossLoopEnabled         *bool    `json:"boss_loop_enabled"`
			AutoPromoteThresholdPct float64  `json:"auto_promote_threshold_pct"`
			AutoFailover            *bool    `json:"auto_failover"`
			CooldownMinutes         int      `json:"cooldown_minutes"`
			MaxFailovers            int      `json:"max_failovers"`
			MaxParallel             int      `json:"max_parallel"`
			AutonomousMission       *string  `json:"autonomous_mission"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
			return
		}
		cur := m.GetBossConfig()
		if req.BossAgent != "" {
			cur.BossAgent = req.BossAgent
		}
		if req.BossModel != "" || req.BossAgent != "" {
			cur.BossModel = strings.TrimSpace(req.BossModel)
		}
		if req.WorkerAgent != "" {
			cur.WorkerAgent = req.WorkerAgent
		}
		if req.WorkerModel != "" || req.WorkerAgent != "" {
			cur.WorkerModel = strings.TrimSpace(req.WorkerModel)
		}
		if len(req.FailoverChain) > 0 {
			cur.FailoverChain = cleanFailoverChain(req.FailoverChain)
		}
		if req.CheckIntervalSec > 0 {
			cur.CheckIntervalSec = req.CheckIntervalSec
		}
		if req.BossLoopEnabled != nil {
			cur.BossLoopEnabled = *req.BossLoopEnabled
		}
		if req.AutoPromoteThresholdPct > 0 {
			cur.AutoPromoteThresholdPct = req.AutoPromoteThresholdPct
		}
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
		if req.AutonomousMission != nil {
			cur.AutonomousMission = strings.TrimSpace(*req.AutonomousMission)
		}
		updated, err := m.SetBossConfig(cur)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		if p, ok := m.GetProfile("deamon-boss"); ok {
			p.Provider = m.pickMainAgent(updated)
			if updated.BossModel != "" || req.BossAgent != "" {
				p.Model = updated.BossModel
			}
			p.CheckIntervalSec = updated.CheckIntervalSec
			_, _ = m.UpsertProfile(p)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"success":         true,
			"boss":            updated,
			"resolved_boss":   m.pickMainAgent(updated),
			"resolved_worker": m.pickWorkerAgent(updated),
			"agents":          m.ListAgents(),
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

func (m *Manager) reportsPath() string {
	return filepath.Join(m.HomeDir, ".demon", "reports.jsonl")
}

// AddReport appends a persistent Boss or Subagent progress report to ~/.demon/reports.jsonl.
func (m *Manager) AddReport(rep Report) (Report, error) {
	rep.Summary = strings.TrimSpace(rep.Summary)
	if rep.Summary == "" {
		return Report{}, fmt.Errorf("report summary cannot be empty")
	}
	if rep.ID == "" {
		rep.ID = "rep-" + uuid.NewString()[:8]
	}
	if rep.Agent == "" {
		rep.Agent = "boss"
	}
	if rep.Status == "" {
		rep.Status = "info"
	}
	if rep.CreatedAt == "" {
		rep.CreatedAt = m.nowFn().UTC().Format(time.RFC3339)
	}

	m.reportMu.Lock()
	p := m.reportsPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		m.reportMu.Unlock()
		return Report{}, err
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		m.reportMu.Unlock()
		return Report{}, err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		m.reportMu.Unlock()
		return Report{}, err
	}
	_, werr := f.Write(append(raw, '\n'))
	_ = f.Close()
	m.reportMu.Unlock()
	if werr != nil {
		return Report{}, werr
	}

	if m.Logs != nil {
		m.Logs.Emit("REPORT", "boss:"+rep.Agent, rep.TaskID, rep.Summary)
	}
	return rep, nil
}

// ListReports reads up to `limit` newest reports from ~/.demon/reports.jsonl.
func (m *Manager) ListReports(limit int) []Report {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	m.reportMu.Lock()
	raw, err := os.ReadFile(m.reportsPath())
	m.reportMu.Unlock()
	if err != nil || len(raw) == 0 {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var out []Report
	for i := len(lines) - 1; i >= 0 && len(out) < limit; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		var r Report
		if json.Unmarshal([]byte(line), &r) == nil && r.Summary != "" {
			out = append(out, r)
		}
	}
	return out
}

// ServeReports handles GET/POST /api/demon/reports.
func (m *Manager) ServeReports(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"success": true,
			"reports": m.ListReports(60),
		})
	case http.MethodPost:
		var req Report
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
			return
		}
		saved, err := m.AddReport(req)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"success": true,
			"report":  saved,
			"reports": m.ListReports(60),
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "GET/POST only"})
	}
}

