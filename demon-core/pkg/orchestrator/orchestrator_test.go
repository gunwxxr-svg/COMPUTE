package orchestrator

import (
	"strings"
	"testing"
	"time"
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
		if len(list) == 1 && list[0].Status != "running" {
			if list[0].Status != "done" || !strings.Contains(list[0].Output, "demon_ok") {
				t.Fatalf("unexpected task result: %+v", list[0])
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("task %s did not finish in time", rec.ID)
}
