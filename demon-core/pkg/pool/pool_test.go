package pool

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPoolFailoverRotationAndSandbox(t *testing.T) {
	home := t.TempDir()
	now := time.Unix(1_700_000_000, 0)
	m := NewManager(home, nil)
	m.nowFn = func() time.Time { return now }

	if _, err := m.Upsert(Account{ID: "oc-1", Provider: "opencode", Label: "OC Key 1", Priority: 10, Enabled: true}, "sk-ant-first-secret-9999", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Upsert(Account{ID: "oc-2", Provider: "opencode", Label: "OC Key 2", Priority: 10, Enabled: true}, "sk-or-second-secret-8888", ""); err != nil {
		t.Fatal(err)
	}

	first, err := m.PickNext("opencode", "", nil)
	if err != nil || first == nil || first.ID != "oc-1" {
		t.Fatalf("expected oc-1 first, got %+v err=%v", first, err)
	}

	// Simulate quota hit on oc-1 -> moves to cooldown, next pick switches to oc-2
	m.MarkResult("oc-1", true, 15, "429 quota exceeded")
	second, err := m.PickNext("opencode", "", nil)
	if err != nil || second == nil || second.ID != "oc-2" {
		t.Fatalf("expected automatic failover to oc-2, got %+v err=%v", second, err)
	}

	env, sbHome, err := m.PrepareSandboxEnv(second, []string{"PATH=/usr/bin"})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "HOME="+sbHome) || !strings.Contains(joined, "OPENROUTER_API_KEY=sk-or-second-secret-8888") {
		t.Fatalf("unexpected sandbox env: %s", joined)
	}

	// Advance clock past 15m cooldown -> oc-1 becomes ready again
	now = now.Add(16 * time.Minute)
	list, err := m.List("opencode")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Status != "ready" || list[1].Status != "ready" {
		t.Fatalf("expected cooldown expiry recovery, got %+v", list)
	}
	// Redaction check
	if strings.Contains(list[0].SecretMasked, "first-secret") {
		t.Fatalf("secret leaked in public view: %+v", list[0])
	}
}

func TestAGYImportAndQuotaDetection(t *testing.T) {
	home := t.TempDir()
	accDir := filepath.Join(home, ".gemini", "demon-accounts")
	if err := os.MkdirAll(accDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tok := `{"id_token_email":"x1@gmail.com","token":{"refresh_token":"rt-xyz"},"writer_id":"old"}`
	if err := os.WriteFile(filepath.Join(accDir, "x1.json"), []byte(tok), 0o600); err != nil {
		t.Fatal(err)
	}

	m := NewManager(home, nil)
	n, err := m.ImportExistingAGY()
	if err != nil || n != 1 {
		t.Fatalf("expected 1 imported AGY account, got n=%d err=%v", n, err)
	}

	picked, err := m.PickNext("agy", "", nil)
	if err != nil || picked == nil || picked.Email != "x1@gmail.com" {
		t.Fatalf("unexpected picked AGY account: %+v err=%v", picked, err)
	}
	_, sbHome, err := m.PrepareSandboxEnv(picked, nil)
	if err != nil {
		t.Fatal(err)
	}
	sbTok, err := os.ReadFile(filepath.Join(sbHome, ".gemini", "jetski-standalone-oauth-token"))
	if err != nil || !strings.Contains(string(sbTok), "rt-xyz") || strings.Contains(string(sbTok), "writer_id") {
		t.Fatalf("unexpected sandbox AGY token: %q err=%v", string(sbTok), err)
	}

	if ok, _ := DetectQuotaError(1, "Error: HTTP 429 resource_exhausted quota exceeded"); !ok {
		t.Fatal("expected quota error detection on exit=1 + 429")
	}
	if ok, _ := DetectQuotaError(0, "fixed issue with 429 rate limit handling"); ok {
		t.Fatal("did not expect quota detection on exitCode=0")
	}
}

func TestPoolHTTPUpsertDefaultsEnabled(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, nil)
	body := bytes.NewBufferString(`{"provider":"opencode","label":"Custom P5","priority":5,"api_key":"gsk_testkey1234"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/demon/pool/upsert", body)
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("unexpected status %d", rec.Code)
	}
	var resp struct {
		Success bool          `json:"success"`
		Account PublicAccount `json:"account"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Success || !resp.Account.Enabled || resp.Account.Status != "ready" {
		t.Fatalf("expected enabled ready account even when enabled omitted: %+v", resp)
	}
}
