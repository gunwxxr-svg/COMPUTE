package logs

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRingBufferAndFilter(t *testing.T) {
	h := NewHub(3)
	h.Emit("info", "orchestrator", "t1", "first")
	h.Emit("warn", "pool", "t1", "second")
	h.Emit("error", "orchestrator", "t2", "third")
	h.Emit("info", "scheduler", "t3", "fourth")

	all := h.Recent(10, "", "")
	if len(all) != 3 {
		t.Fatalf("expected ring cap 3, got %d", len(all))
	}
	if all[0].Message != "second" || all[2].Message != "fourth" {
		t.Fatalf("unexpected ring order: %+v", all)
	}

	filtered := h.Recent(10, "", "orchestrator")
	if len(filtered) != 1 || filtered[0].TaskID != "t2" {
		t.Fatalf("unexpected filtered logs: %+v", filtered)
	}
}

func TestEmitChunkAndHTTP(t *testing.T) {
	h := NewHub(20)
	h.EmitChunk("orchestrator", "t9", "line one\r\n\r\nline two\n")

	req := httptest.NewRequest(http.MethodGet, "/api/demon/logs/recent?limit=10", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("unexpected HTTP %d", rec.Code)
	}
	var resp struct {
		Success bool    `json:"success"`
		Logs    []Entry `json:"logs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Success || len(resp.Logs) != 2 {
		t.Fatalf("expected 2 streamed lines, got %+v", resp)
	}
}
