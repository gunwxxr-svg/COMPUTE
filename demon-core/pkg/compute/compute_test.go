package compute

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"demon-agent/pkg/repos"
)

func TestDispatchAutoSelectsWorkerRepo(t *testing.T) {
	dir := t.TempDir()
	regPath := filepath.Join(dir, "repos", "repos.yaml")
	if err := os.MkdirAll(filepath.Dir(regPath), 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `repos:
  - id: repo-01
    name: COMPUTE
    url: https://github.com/gunwxxr-svg/COMPUTE
    account: acct1
    branch: Deamon
    role: self-brain
    compute_enabled: true
    workflow: build-demon.yml
    token_env: GH_TOKEN_ACCT1
    mission: Brain
  - id: repo-02
    name: worker-02
    url: https://github.com/gunwxxr-svg/worker-02
    account: acct2
    branch: main
    role: compute-worker
    compute_enabled: true
    workflow: demon-compute-worker.yml
    token_env: GH_TOKEN_ACCT2
    mission: Compute
`
	if err := os.WriteFile(regPath, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_TOKEN_ACCT1", "tok-1")
	t.Setenv("GH_TOKEN_ACCT2", "tok-2")

	var gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	rm := repos.NewManager(dir, dir)
	cm := NewManager(dir, rm)
	cm.APIBase = srv.URL

	res, err := cm.Dispatch(context.Background(), "auto", "", "", map[string]string{"task": "heavy-job"})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/repos/gunwxxr-svg/worker-02/actions/workflows/demon-compute-worker.yml/dispatches" {
		t.Fatalf("unexpected path: %s", gotPath)
	}
	if gotAuth != "Bearer tok-2" {
		t.Fatalf("unexpected auth header: %s", gotAuth)
	}
	raw, _ := json.Marshal(res)
	if len(raw) == 0 || res["repo_id"] != "repo-02" {
		t.Fatalf("unexpected dispatch result: %s", string(raw))
	}
}
