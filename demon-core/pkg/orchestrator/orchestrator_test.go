package orchestrator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"demon-agent/pkg/logs"
	"demon-agent/pkg/pool"
)

func TestShellTaskExecution(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir, dir, nil, nil, nil, nil)

	agents := m.ListAgents()
	if len(agents) < 6 {
		t.Fatalf("expected agent catalog, got %d", len(agents))
	}

	rec, err := m.StartTask("shell", "echo demon_ok", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		list := m.ListTasks()
		if len(list) == 1 && list[0].Status != "running" && list[0].Status != "queued" {
			if list[0].Status != "done" || !strings.Contains(list[0].Output, "demon_ok") {
				t.Fatalf("unexpected task result: %+v", list[0])
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("task %s did not finish in time", rec.ID)
}

func TestSelectableBossAndAutoQuotaFailover(t *testing.T) {
	home := t.TempDir()
	logHub := logs.NewHub(100)
	poolMgr := pool.NewManager(home, logHub)

	// Two pooled OpenCode accounts: first raises 429 quota error, second succeeds cleanly.
	if _, err := poolMgr.Upsert(pool.Account{ID: "oc-quota", Provider: "opencode", Label: "Quota Acct", Priority: 1, Enabled: true}, "BAD_KEY", "TEST_MODE_KEY"); err != nil {
		t.Fatal(err)
	}
	if _, err := poolMgr.Upsert(pool.Account{ID: "oc-good", Provider: "opencode", Label: "Backup Acct", Priority: 2, Enabled: true}, "GOOD_KEY", "TEST_MODE_KEY"); err != nil {
		t.Fatal(err)
	}

	fakeOpencode := filepath.Join(home, "fake-opencode")
	script := `#!/bin/sh
if [ "$TEST_MODE_KEY" = "BAD_KEY" ]; then
  echo "HTTP 429 quota exceeded for current key" >&2
  exit 1
fi
echo "SUCCESS_FROM_BACKUP:$DEMON_ACCOUNT_ID"
exit 0
`
	if err := os.WriteFile(fakeOpencode, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	m := NewManager(home, home, nil, nil, map[string]string{"opencode": fakeOpencode}, nil)
	m.Pool = poolMgr
	m.Logs = logHub
	m.Port = "1234"
	m.SecToken = "tok123456789"

	bossCfg, err := m.SetBossConfig(BossConfig{
		BossAgent:       "opencode",
		AutoFailover:    true,
		CooldownMinutes: 15,
		MaxFailovers:    3,
		MaxParallel:     2,
	})
	if err != nil || bossCfg.BossAgent != "opencode" {
		t.Fatalf("failed to set Boss: %+v err=%v", bossCfg, err)
	}

	rec, err := m.StartTask("main", "build module", home, "")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Agent != "opencode" || rec.Role != "boss" {
		t.Fatalf("expected main task routed to opencode boss, got %+v", rec)
	}

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		list := m.ListTasks()
		if len(list) == 1 && (list[0].Status == "done" || list[0].Status == "error") {
			got := list[0]
			if got.Status != "done" || got.Failovers != 1 || got.AccountID != "oc-good" || !strings.Contains(got.Output, "SUCCESS_FROM_BACKUP:oc-good") {
				t.Fatalf("unexpected failover result: %+v", got)
			}
			// Verify logs streamed both the failover and final completion
			recent := logHub.Recent(50, got.ID, "")
			if len(recent) < 3 {
				t.Fatalf("expected streamed logs for failover task, got %d", len(recent))
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("failover task did not complete in time")
}

func TestScheduleTrigger(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, nil, nil, nil, nil)
	sched, err := m.UpsertSchedule(Schedule{
		Name:            "Heartbeat Echo",
		Agent:           "shell",
		Prompt:          "echo heartbeat_ok",
		IntervalMinutes: 1,
		Enabled:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Backdate NextRunAt so CheckSchedulesOnce triggers it immediately.
	sched.NextRunAt = time.Now().UTC().Add(-1 * time.Minute).Format(time.RFC3339)
	if _, err := m.UpsertSchedule(sched); err != nil {
		t.Fatal(err)
	}
	if n := m.CheckSchedulesOnce(); n != 1 {
		t.Fatalf("expected 1 triggered schedule, got %d", n)
	}
}

func TestClockTimeAndOneShotSchedules(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, nil, nil, nil, nil)
	// Fixed clock: 2026-12-30 03:00 UTC == 08:30 IST (before 09:00 IST today)
	m.nowFn = func() time.Time {
		return time.Date(2026, 12, 30, 3, 0, 0, 0, time.UTC)
	}

	s, err := m.UpsertSchedule(Schedule{
		Name:     "Morning Upload",
		Agent:    "shell",
		Prompt:   "echo morning_ist",
		AtTime:   "9:00",
		Timezone: "Asia/Kolkata",
		Enabled:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.AtTime != "09:00" || s.NextRunAt != "2026-12-30T03:30:00Z" {
		t.Fatalf("expected 03:30Z (09:00 IST) today, got %+v", s)
	}

	// Simulate 09:00 IST firing -> NextRunAt rolls to tomorrow 2026-12-31T03:30:00Z.
	m.nowFn = func() time.Time {
		return time.Date(2026, 12, 30, 3, 30, 5, 0, time.UTC)
	}
	rec, err := m.RunScheduleNow(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	list, _ := m.LoadSchedules()
	if len(list) != 1 || list[0].LastRunDate != "2026-12-30" || list[0].NextRunAt != "2026-12-31T03:30:00Z" {
		t.Fatalf("expected tomorrow rollover, got %+v", list)
	}

	// Wait briefly for shell task to finish and check auto-created Report.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		reps := m.ListReports(10)
		if len(reps) > 0 && reps[0].TaskID == rec.ID {
			if reps[0].Status != "done" || !strings.Contains(reps[0].Summary, "morning_ist") {
				t.Fatalf("unexpected auto report: %+v", reps[0])
			}
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	// One-shot RunAt disables itself after firing.
	one, err := m.UpsertSchedule(Schedule{
		Name:    "One Shot Job",
		Agent:   "shell",
		Prompt:  "echo oneshot_ok",
		RunAt:   "2026-12-30T03:31:00Z",
		Enabled: true,
	})
	if err != nil || !one.OneShot {
		t.Fatalf("expected one-shot schedule, got %+v err=%v", one, err)
	}
	if _, err := m.RunScheduleNow(one.ID); err != nil {
		t.Fatal(err)
	}
	after, _ := m.LoadSchedules()
	foundDisabled := false
	for _, item := range after {
		if item.ID == one.ID && !item.Enabled && item.NextRunAt == "" {
			foundDisabled = true
		}
	}
	if !foundDisabled {
		t.Fatalf("expected one-shot schedule to auto-disable, got %+v", after)
	}
}

func TestBossTurboPromptDirective(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, nil, nil, nil, nil)
	rec := &TaskRecord{ID: "task-abc12345", Agent: "opencode", Role: "boss"}
	prompt := m.composePrompt(rec, "opencode", "boss", defaultBossConfig(), TaskOptions{Prompt: "daily youtube pipeline 9 bje"})
	for _, want := range []string{"TURBO_FULL_ACCESS", "STRICT HIERARCHY", "gunwxxr-svg/COMPUTE", "--ctl schedule-at", "daily youtube pipeline 9 bje"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("composed Boss prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestWorkerRoutingAndCodexFlags(t *testing.T) {
	home := t.TempDir()
	fakeCodex := filepath.Join(home, "codex")
	err := os.WriteFile(fakeCodex, []byte("#!/bin/sh\necho 'Usage: codex exec [OPTIONS]'\necho '  --dangerously-bypass-approvals-and-sandbox'\necho '  --skip-git-repo-check'\n"), 0o755)
	if err != nil {
		t.Fatal(err)
	}
	flags := codexExecFlags(fakeCodex)
	joined := strings.Join(flags, " ")
	if !strings.Contains(joined, "--dangerously-bypass-approvals-and-sandbox") || !strings.Contains(joined, "--skip-git-repo-check") {
		t.Fatalf("expected bypass and skip-git-repo-check flags, got %v", flags)
	}

	m := NewManager(home, home, nil, nil, map[string]string{"codex": fakeCodex}, nil)
	cfg, err := m.SetBossConfig(BossConfig{BossAgent: "claude", WorkerAgent: "codex"})
	if err != nil || cfg.WorkerAgent != "codex" {
		t.Fatalf("unexpected boss config: %+v err=%v", cfg, err)
	}
	if got := m.pickWorkerAgent(cfg); got != "codex" {
		t.Fatalf("expected pickWorkerAgent codex, got %q", got)
	}
}

func TestAPIAgentProvidersAndBossBackoff(t *testing.T) {
	home := t.TempDir()
	pm := pool.NewManager(home, nil)
	if _, err := pm.Upsert(pool.Account{
		Provider: "openrouter",
		Kind:     "api_key",
		Label:    "My Free OpenRouter",
		Model:    "deepseek/deepseek-chat-v3-0324:free",
		Enabled:  true,
	}, "sk-or-v1-test123", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := pm.Upsert(pool.Account{
		Provider: "groq",
		Kind:     "api_key",
		Label:    "Fast Groq Key",
		Model:    "llama-3.3-70b-versatile",
		Enabled:  true,
	}, "gsk_test123", ""); err != nil {
		t.Fatal(err)
	}

	m := NewManager(home, home, nil, nil, nil, nil)
	m.Pool = pm

	for _, prov := range []string{"gemini", "custom", "openrouter", "groq", "openai", "anthropic", "deepseek", "xai"} {
		if !isAPIAgent(prov) {
			t.Fatalf("expected isAPIAgent(%q) == true", prov)
		}
	}
	if isAPIAgent("agy") || isAPIAgent("shell") {
		t.Fatalf("agy and shell should not be marked pure API agents")
	}

	acc, err := pm.PickNext("openrouter", "", nil)
	if err != nil || acc == nil {
		t.Fatalf("expected openrouter pooled account, got %+v err=%v", acc, err)
	}
	if !shouldUseAPIRunner("opencode", acc, TaskOptions{}) {
		t.Fatalf("expected pooled api_key account to bypass CLI spawn")
	}

	bossRec := &TaskRecord{ID: "task-bossfail", Agent: "gemini", Role: "boss", started: m.nowFn().UTC()}
	m.finishTask(bossRec, "error", 1)
	if m.bossConsecFails.Load() != 1 || m.bossNextWakeUnix.Load() == 0 {
		t.Fatalf("expected Boss backoff after error, fails=%d wake=%d", m.bossConsecFails.Load(), m.bossNextWakeUnix.Load())
	}
	m.finishTask(&TaskRecord{ID: "task-bossok", Agent: "gemini", Role: "boss", started: m.nowFn().UTC()}, "done", 0)
	if m.bossConsecFails.Load() != 0 || m.bossNextWakeUnix.Load() != 0 {
		t.Fatalf("expected Boss backoff reset after done, fails=%d wake=%d", m.bossConsecFails.Load(), m.bossNextWakeUnix.Load())
	}
}


