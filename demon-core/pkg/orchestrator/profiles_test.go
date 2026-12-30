package orchestrator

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

	"demon-agent/pkg/logs"
	"demon-agent/pkg/pool"
)

func TestAgentProfilesMindsTeamsKaggleAndQuotas(t *testing.T) {
	home := t.TempDir()
	logHub := logs.NewHub(50)
	poolMgr := pool.NewManager(home, logHub)

	// Add mock Gemini API server returning thought + text response
	geminiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "generateContent") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"candidates":[{
				"content":{
					"parts":[
						{"text":"Checking subagent instructions...", "thought":true},
						{"text":"GEMINI_WORKER_OK"}
					]
				}
			}]
		}`))
	}))
	defer geminiSrv.Close()

	if _, err := poolMgr.Upsert(pool.Account{
		ID:       "gem-key-1",
		Provider: "gemini",
		Label:    "Gemini Key 1",
		Model:    "gemini-2.5-flash",
		BaseURL:  geminiSrv.URL,
		Priority: 1,
		Enabled:  true,
	}, "AIzaTestKey123456", ""); err != nil {
		t.Fatal(err)
	}

	m := NewManager(home, home, nil, nil, nil, nil)
	m.Pool = poolMgr
	m.Logs = logHub

	// 1. Default Top Boss profile must always exist with .md mind
	profiles, err := m.ListProfiles()
	if err != nil || len(profiles) == 0 || !profiles[0].IsTopBoss || !strings.Contains(profiles[0].MindMarkdown, "DEAMON") {
		t.Fatalf("expected seeded Top Boss profile, got %+v err=%v", profiles, err)
	}

	// 2. Create two distinct subagents using the same Gemini model + separate .md minds
	for _, spec := range []struct {
		id, name, mind string
	}{
		{"gem-coder", "Gemini Coder", "# Coder Mind\nWrite clean patches."},
		{"gem-researcher", "Gemini Researcher", "# Researcher Mind\nFind docs & facts."},
	} {
		if _, err := m.UpsertProfile(AgentProfile{
			ID:           spec.id,
			Name:         spec.name,
			Role:         "Subagent",
			Provider:     "gemini",
			Model:        "gemini-2.5-flash",
			AccountID:    "gem-key-1",
			MindMarkdown: spec.mind,
			Tools:        []string{"shell", "kaggle"},
			Repos:        []string{"repo-01", "repo-99"},
		}); err != nil {
			t.Fatal(err)
		}
		md, err := os.ReadFile(filepath.Join(home, ".demon", "minds", spec.id+".md"))
		if err != nil || !strings.Contains(string(md), strings.Split(spec.mind, "\n")[0]) {
			t.Fatalf("expected persisted .md mind for %s, got %q err=%v", spec.id, string(md), err)
		}
	}

	// 3. Cannot delete Top Boss
	if err := m.DeleteProfile("deamon-boss"); err == nil {
		t.Fatalf("expected error deleting Top Boss profile")
	}

	// 4. Configure Kaggle credentials via /api/demon/tools/kaggle
	req := httptest.NewRequest(http.MethodPost, "/api/demon/tools/kaggle", bytes.NewBufferString(`{"username":"demonuser","key":"kg_secret_1234"}`))
	rw := httptest.NewRecorder()
	m.ServeTools(rw, req)
	if rw.Code != http.StatusOK || !strings.Contains(rw.Body.String(), `"kaggle_ready":true`) {
		t.Fatalf("kaggle save failed: %s", rw.Body.String())
	}
	if _, err := os.Stat(filepath.Join(home, ".kaggle", "kaggle.json")); err != nil {
		t.Fatalf("expected kaggle.json written: %v", err)
	}

	// 5. Run tracked subagent task and verify thread transcript + status update
	rec, err := m.RunAgentProfile("gem-coder", "Check Kaggle repo-01", "boss", "")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var done bool
	for time.Now().Before(deadline) {
		p, _ := m.GetProfile("gem-coder")
		if p.Status == "idle" && len(m.GetThread("gem-coder")) >= 2 {
			done = true
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !done {
		t.Fatalf("gem-coder task %s did not finish", rec.ID)
	}
	msgs := m.GetThread("gem-coder")
	if len(msgs) != 2 || msgs[0].From != "boss" || !strings.Contains(msgs[1].Content, "GEMINI_WORKER_OK") {
		t.Fatalf("unexpected agent thread: %+v", msgs)
	}

	// 6. Verify Weekly schedule computation & Quotas endpoint
	wk, err := m.UpsertSchedule(Schedule{
		Name:       "Weekly Report",
		Agent:      "deamon-boss",
		Prompt:     "Summarize status",
		AtTime:     "09:30",
		DaysOfWeek: []string{"Mon", "Thu"},
		Enabled:    true,
	})
	if err != nil || wk.ScheduleType != "weekly" || wk.NextRunAt == "" {
		t.Fatalf("weekly schedule failed: %+v err=%v", wk, err)
	}

	qReq := httptest.NewRequest(http.MethodGet, "/api/demon/quotas", nil)
	qRW := httptest.NewRecorder()
	m.ServeQuotas(qRW, qReq)
	var qBody map[string]any
	if err := json.Unmarshal(qRW.Body.Bytes(), &qBody); err != nil || qBody["success"] != true {
		t.Fatalf("quotas response failed: %s", qRW.Body.String())
	}
}
