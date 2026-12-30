package connectors

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConnectorUpsertMaskAndDispatch(t *testing.T) {
	var gotAuth string
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		buf := make([]byte, 256)
		n, _ := r.Body.Read(buf)
		gotBody = string(buf[:n])
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"uploaded":"yt-video-1"}`))
	}))
	defer srv.Close()

	home := t.TempDir()
	mgr := NewManager(home, nil)

	c, err := mgr.Upsert(Connector{
		ID:       "yt-main",
		Name:     "YouTube Upload Bridge",
		Kind:     "youtube",
		Endpoint: srv.URL,
		Method:   "POST",
		AuthType: "bearer",
		Enabled:  true,
		Meta:     map[string]string{"channel": "main"},
	}, "super_secret_youtube_oauth_9876")
	if err != nil {
		t.Fatal(err)
	}
	if !c.HasSecret || strings.Contains(c.MaskHint, "9876") == false && !strings.Contains(c.MaskHint, "****") {
		t.Fatalf("unexpected mask hint: %+v", c)
	}

	// Ensure GET HTTP response never exposes full secret.
	req := httptest.NewRequest(http.MethodGet, "/api/demon/connectors", nil)
	rec := httptest.NewRecorder()
	mgr.ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "super_secret_youtube_oauth_9876") {
		t.Fatalf("secret leaked in GET response: %s", rec.Body.String())
	}

	code, body, err := mgr.Dispatch("yt-main", json.RawMessage(`{"title":"DEAMON Test"}`))
	if err != nil || code != 200 || !strings.Contains(body, "yt-video-1") {
		t.Fatalf("dispatch failed: code=%d body=%s err=%v", code, body, err)
	}
	if gotAuth != "Bearer super_secret_youtube_oauth_9876" || !strings.Contains(gotBody, "DEAMON Test") {
		t.Fatalf("unexpected outbound request: auth=%q body=%q", gotAuth, gotBody)
	}

	if err := mgr.Remove("yt-main"); err != nil {
		t.Fatal(err)
	}
	list, _ := mgr.List()
	if len(list) != 0 {
		t.Fatalf("expected 0 connectors after remove, got %d", len(list))
	}
}
