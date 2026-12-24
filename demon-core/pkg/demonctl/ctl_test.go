package demonctl

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCtlBossAndDelegate(t *testing.T) {
	var seenPath, seenToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenToken = r.Header.Get("X-Demon-Token")
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
	}))
	defer srv.Close()

	t.Setenv("DEMON_API_URL", srv.URL)
	t.Setenv("DEMON_TOKEN", "abc123def456")

	if code := Run([]string{"boss", "opencode"}); code != 0 {
		t.Fatalf("expected exit 0, got %d", code)
	}
	if seenPath != "/api/demon/boss" || seenToken != "abc123def456" {
		t.Fatalf("unexpected request: path=%q token=%q", seenPath, seenToken)
	}

	if code := Run([]string{"delegate", "claude", "audit", "repo"}); code != 0 {
		t.Fatalf("expected delegate exit 0, got %d", code)
	}
	if seenPath != "/api/demon/tasks" {
		t.Fatalf("expected /api/demon/tasks, got %q", seenPath)
	}
}
