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
