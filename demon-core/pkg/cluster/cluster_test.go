package cluster

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestParseMemInfo(t *testing.T) {
	sample := `MemTotal:        1003520 kB
MemFree:          124000 kB
MemAvailable:     480256 kB
SwapTotal:       4194304 kB
SwapFree:        4000000 kB
`
	m := parseMemInfo(sample)
	if m.RAMTotalMB != 980 || m.RAMAvailMB != 469 || m.SwapTotalMB != 4096 || m.SwapFreeMB != 3906 {
		t.Fatalf("unexpected parsed mem stats: %+v", m)
	}
}

func TestProbeVM2(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok","version":"1.0.0"}`))
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	host, port, _ := net.SplitHostPort(u.Host)
	t.Setenv("VM2_HOST", host)
	t.Setenv("VM2_PORT", port)

	m := NewManager(t.TempDir(), nil)
	res := m.ProbeVM2(context.Background())
	if online, _ := res["online"].(bool); !online {
		t.Fatalf("expected VM2 online=true, got %+v", res)
	}
}
