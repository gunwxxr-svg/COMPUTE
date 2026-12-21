package pwa

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPWAServesEmbeddedAndOverride(t *testing.T) {
	h := Handler(t.TempDir())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "DEAMON") {
		t.Fatalf("unexpected PWA root response: %d %s", rec.Code, rec.Body.String())
	}

	recJS := httptest.NewRecorder()
	h.ServeHTTP(recJS, httptest.NewRequest(http.MethodGet, "/app/sw.js", nil))
	if recJS.Code != http.StatusOK || recJS.Header().Get("Service-Worker-Allowed") != "/app/" {
		t.Fatalf("unexpected sw.js response: %d headers=%v", recJS.Code, recJS.Header())
	}
}
