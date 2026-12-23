package repos

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadAndUpsertRepos(t *testing.T) {
	dir := t.TempDir()
	regPath := filepath.Join(dir, "repos", "repos.yaml")
	if err := os.MkdirAll(filepath.Dir(regPath), 0o755); err != nil {
		t.Fatal(err)
	}
	sample := `repos:
  - id: repo-01
    name: COMPUTE
    url: https://github.com/gunwxxr-svg/COMPUTE
    account: acct1
    branch: Deamon
    role: self-brain
    compute_enabled: true
    workflow: build-demon.yml
    token_env: GH_TOKEN_ACCT1
    mission: Self brain
  - id: repo-02
    name: worker-02
    url: https://github.com/OWNER/REPO_02
    account: acct2
    branch: main
    role: compute-worker
    compute_enabled: true
    workflow: demon-compute-worker.yml
    token_env: GH_TOKEN_ACCT2
    mission: Placeholder
`
	if err := os.WriteFile(regPath, []byte(sample), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_TOKEN_ACCT1", "ghp_testtoken_12345")
	t.Setenv("GH_TOKEN_ACCT2", "")

	m := NewManager(dir, dir)
	list, err := m.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("got %d entries, want 2", len(list))
	}
	if !list[0].Configured || list[0].OwnerRepo != "gunwxxr-svg/COMPUTE" || !list[0].TokenPresent {
		t.Fatalf("repo-01 unexpected: %+v", list[0])
	}
	if list[1].Configured || list[1].OwnerRepo != "" {
		t.Fatalf("placeholder repo-02 marked configured: %+v", list[1])
	}

	updated, err := m.Upsert(RepoEntry{
		ID:             "repo-02",
		Name:           "real-worker",
		URL:            "https://github.com/gunwxxr-svg/worker-two",
		Account:        "acct2",
		Branch:         "main",
		Role:           "compute-worker",
		ComputeEnabled: true,
		Workflow:       "demon-compute-worker.yml",
		TokenEnv:       "GH_TOKEN_ACCT2",
		Mission:        "Run parallel tasks",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(updated) != 2 || updated[1].OwnerRepo != "gunwxxr-svg/worker-two" || !updated[1].Configured {
		t.Fatalf("upsert failed: %+v", updated[1])
	}

	t.Setenv("GH_TOKEN_ACCT3", "ghp_acct3_secret")
	if got := m.ResolveToken(RepoEntry{Account: "acct3"}); got != "ghp_acct3_secret" {
		t.Fatalf("acct3 token mismatch: got %q", got)
	}
}
