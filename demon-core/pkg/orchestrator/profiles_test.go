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
	if len(msgs) != 2 || msgs[0].From != "boss" || !strings.Contains(msgs[1].Content, "GEMINI_WORKER_OK") || !strings.Contains(msgs[1].Thought, "Checking subagent instructions") {
		t.Fatalf("unexpected agent thread: %+v", msgs)
	}

	// Verify creating multiple agents without explicit IDs on the same model creates distinct profiles
	pA, err := m.UpsertProfile(AgentProfile{Name: "Gemini Worker", Provider: "gemini", Model: "gemini-2.5-flash"})
	if err != nil {
		t.Fatal(err)
	}
	pB, err := m.UpsertProfile(AgentProfile{Name: "Gemini Worker", Provider: "gemini", Model: "gemini-2.5-flash"})
	if err != nil {
		t.Fatal(err)
	}
	if pA.ID == pB.ID {
		t.Fatalf("expected unique IDs for same-model agents, both got %q", pA.ID)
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

	m.CheckBossLoopOnce()
	qReq := httptest.NewRequest(http.MethodGet, "/api/demon/quotas", nil)
	qRW := httptest.NewRecorder()
	m.ServeQuotas(qRW, qReq)
	var qBody map[string]any
	if err := json.Unmarshal(qRW.Body.Bytes(), &qBody); err != nil || qBody["success"] != true {
		t.Fatalf("quotas response failed: %s", qRW.Body.String())
	}
	if qBody["last_boss_check_at"] == "" {
		t.Fatalf("expected last_boss_check_at set after CheckBossLoopOnce: %+v", qBody)
	}
	provs, _ := qBody["providers"].([]any)
	if len(provs) == 0 {
		t.Fatalf("expected providers in quota response")
	}
}

func TestProactiveBossFailoverPromotesNextInChain(t *testing.T) {
	home := t.TempDir()
	poolMgr := pool.NewManager(home, nil)
	if _, err := poolMgr.Upsert(pool.Account{ID: "gem-1", Provider: "gemini", Label: "Gem", Model: "gemini-2.5-flash", Priority: 1, Enabled: true}, "k1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := poolMgr.Upsert(pool.Account{ID: "cust-1", Provider: "custom", Label: "DS", Model: "deepseek-chat", BaseURL: "http://127.0.0.1:9999", Priority: 2, Enabled: true}, "k2", ""); err != nil {
		t.Fatal(err)
	}
	poolMgr.MarkResult("gem-1", true, 15, "429 quota")

	m := NewManager(home, home, nil, nil, nil, nil)
	m.Pool = poolMgr
	boss := defaultBossConfig()
	boss.BossAgent = "gemini"
	boss.FailoverChain = []string{"gemini", "custom"}
	if _, err := m.SetBossConfig(boss); err != nil {
		t.Fatal(err)
	}
	m.checkProactiveBossFailover(boss)
	after := m.GetBossConfig()
	if after.BossAgent != "custom" {
		t.Fatalf("expected proactive promotion to custom, got %q", after.BossAgent)
	}
}

func TestNestedSubagentHierarchyAndLiveThread(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, nil, nil, nil, nil)

	lead, err := m.UpsertProfile(AgentProfile{
		ID:       "content-lead",
		Name:     "Content Lead",
		Role:     "Project Lead",
		Provider: "shell",
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := m.UpsertProfile(AgentProfile{
		ID:       "script-writer",
		Name:     "Script Writer",
		Role:     "Writer",
		ParentID: lead.ID,
		Provider: "shell",
	})
	if err != nil || child.ParentID != "content-lead" {
		t.Fatalf("expected parent_id content-lead, got %+v err=%v", child, err)
	}
	grandchild, err := m.UpsertProfile(AgentProfile{
		ID:       "seo-checker",
		Name:     "SEO Checker",
		Role:     "QA",
		ParentID: child.ID,
		Provider: "shell",
	})
	if err != nil || grandchild.ParentID != "script-writer" {
		t.Fatalf("expected nested parent_id script-writer, got %+v err=%v", grandchild, err)
	}

	// Verify live step shows while working and clears on completion; live task output appears in GetThread
	rec, err := m.RunAgentProfile(child.ID, "echo STEP_ONE; sleep 0.25; echo STEP_TWO", "boss", "")
	if err != nil {
		t.Fatal(err)
	}
	m.SetProfileLiveStep(child.ID, "$ echo STEP_ONE")
	pLive, ok := m.GetProfile(child.ID)
	if !ok || pLive.Status != "working" || pLive.LiveStep == "" {
		t.Fatalf("expected live_step on working profile, got %+v", pLive)
	}
	liveMsgs := m.GetThread(child.ID)
	if len(liveMsgs) < 2 || liveMsgs[len(liveMsgs)-1].Status != "running" {
		t.Fatalf("expected live running message in thread, got %+v", liveMsgs)
	}

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		pNow, _ := m.GetProfile(child.ID)
		if pNow.Status == "idle" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	finalProf, _ := m.GetProfile(child.ID)
	if finalProf.Status != "idle" || finalProf.LiveStep != "" {
		t.Fatalf("expected finished idle profile with cleared live_step for task %s, got %+v", rec.ID, finalProf)
	}

	// Deleting middle parent re-parents grandchild cleanly to content-lead
	if err := m.DeleteProfile(child.ID); err != nil {
		t.Fatal(err)
	}
	gcAfter, ok := m.GetProfile(grandchild.ID)
	if !ok || gcAfter.ParentID != "content-lead" {
		t.Fatalf("expected grandchild re-parented to content-lead, got %+v", gcAfter)
	}
}

func TestCreateProjectAndProactiveEndpoint(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, nil, nil, nil, nil)

	createReq := httptest.NewRequest(http.MethodPost, "/api/demon/projects/create", bytes.NewBufferString(`{"name":"YouTube Studio"}`))
	createRW := httptest.NewRecorder()
	m.ServeProjects(createRW, createReq)
	if createRW.Code != http.StatusOK || !strings.Contains(createRW.Body.String(), `"success":true`) {
		t.Fatalf("ServeProjects create failed: %s", createRW.Body.String())
	}
	expectedDir := filepath.Join(home, "projects", "YouTube-Studio")
	if _, err := os.Stat(filepath.Join(expectedDir, "drive")); err != nil {
		t.Fatalf("expected VM project + drive dir %s: %v", expectedDir, err)
	}
	pw, ok := m.ProjectForPath(expectedDir)
	if !ok || pw.DriveFolder != "gdrive:DEAMON/YouTube-Studio" {
		t.Fatalf("expected ProjectForPath Drive link, got %+v ok=%v", pw, ok)
	}

	m.AppendThreadMessage("deamon-boss", ThreadMessage{
		From:    "agent",
		Content: "[ASK X] Should I auto-sync YouTube-Studio outputs every hour to gdrive:DEAMON/YouTube-Studio?",
		Status:  "done",
	})
	proReq := httptest.NewRequest(http.MethodGet, "/api/demon/proactive", nil)
	proRW := httptest.NewRecorder()
	m.ServeProactive(proRW, proReq)
	if proRW.Code != http.StatusOK || !strings.Contains(proRW.Body.String(), "[ASK X]") {
		t.Fatalf("ServeProactive missing proactive question: %s", proRW.Body.String())
	}
}


