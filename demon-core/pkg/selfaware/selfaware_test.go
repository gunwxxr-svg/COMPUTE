package selfaware

import (
	"os"
	"strings"
	"testing"

	"demon-agent/pkg/repos"
)

func TestBuildContextAndSyncFile(t *testing.T) {
	dir := t.TempDir()
	rm := repos.NewManager(dir, dir)
	m := NewManager(dir, dir, "1234", rm, nil, nil)

	ctx := m.BuildContext()
	if !strings.Contains(ctx, "DEAMON (Demon Agent)") || !strings.Contains(ctx, "VM-1") {
		t.Fatalf("missing core blueprint in context: %s", ctx)
	}
	p, err := m.SyncFile()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p)
	if err != nil || len(raw) == 0 {
		t.Fatalf("synced file empty or missing: %v", err)
	}
}
