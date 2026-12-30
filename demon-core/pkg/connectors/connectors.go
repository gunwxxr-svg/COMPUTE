// Package connectors manages external internet service bridges (YouTube, Social APIs,
// webhooks, and custom REST integrations) with masked secret storage (~/.demon/).
package connectors

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"demon-agent/pkg/logs"

	"github.com/google/uuid"
)

// Connector describes an external internet / social / upload / webhook integration.
type Connector struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Kind      string            `json:"kind"` // youtube | google_oauth | social | webhook | custom
	Endpoint  string            `json:"endpoint,omitempty"`
	Method    string            `json:"method,omitempty"` // POST | GET | PUT
	AuthType  string            `json:"auth_type,omitempty"` // bearer | header | none
	Header    string            `json:"header,omitempty"`    // e.g. X-API-Key
	SecretEnv string            `json:"secret_env,omitempty"`
	RepoHint  string            `json:"repo_hint,omitempty"` // optional GitHub worker repo for zero-egress heavy uploads (e.g. YouTube)
	Enabled   bool              `json:"enabled"`
	HasSecret bool              `json:"has_secret"`
	MaskHint  string            `json:"mask_hint,omitempty"`
	Meta      map[string]string `json:"meta,omitempty"`
	UpdatedAt string            `json:"updated_at"`
}

// Manager persists connectors metadata + secrets securely on VM disk.
type Manager struct {
	HomeDir string
	Logs    *logs.Hub
	Client  *http.Client
	mu      sync.Mutex
}

// NewManager creates a connector manager under homeDir/.demon.
func NewManager(homeDir string, logHub *logs.Hub) *Manager {
	return &Manager{
		HomeDir: homeDir,
		Logs:    logHub,
		Client:  &http.Client{Timeout: 30 * time.Second},
	}
}

func (m *Manager) metaPath() string {
	return filepath.Join(m.HomeDir, ".demon", "connectors.json")
}

func (m *Manager) secretPath() string {
	return filepath.Join(m.HomeDir, ".demon", "connectors_secrets.json")
}

func maskSecret(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) <= 8 {
		return "****"
	}
	return s[:4] + "..." + s[len(s)-4:]
}

func (m *Manager) loadMetaLocked() ([]Connector, error) {
	raw, err := os.ReadFile(m.metaPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, nil
	}
	var list []Connector
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	return list, nil
}

func (m *Manager) saveMetaLocked(list []Connector) error {
	p := m.metaPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, raw, 0o600)
}

func (m *Manager) loadSecretsLocked() map[string]string {
	raw, err := os.ReadFile(m.secretPath())
	if err != nil || len(raw) == 0 {
		return map[string]string{}
	}
	var sec map[string]string
	if json.Unmarshal(raw, &sec) != nil || sec == nil {
		return map[string]string{}
	}
	return sec
}

func (m *Manager) saveSecretsLocked(sec map[string]string) error {
	p := m.secretPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(sec, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, raw, 0o600)
}

// List returns saved connectors sorted by ID (secrets never included).
func (m *Manager) List() ([]Connector, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.loadMetaLocked()
	if err != nil {
		return nil, err
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	return list, nil
}

// Upsert saves or updates a connector and stores any provided secret separately (chmod 600).
func (m *Manager) Upsert(in Connector, secret string) (Connector, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Kind = strings.ToLower(strings.TrimSpace(in.Kind))
	in.Endpoint = strings.TrimSpace(in.Endpoint)
	in.Method = strings.ToUpper(strings.TrimSpace(in.Method))
	in.AuthType = strings.ToLower(strings.TrimSpace(in.AuthType))
	in.Header = strings.TrimSpace(in.Header)
	in.SecretEnv = strings.TrimSpace(in.SecretEnv)
	if in.Kind == "" {
		in.Kind = "webhook"
	}
	if in.Name == "" {
		in.Name = strings.ToUpper(in.Kind) + " Bridge"
	}
	if in.Method == "" {
		in.Method = http.MethodPost
	}
	if in.AuthType == "" {
		in.AuthType = "bearer"
	}
	if in.ID == "" {
		in.ID = "conn-" + uuid.NewString()[:8]
	}
	in.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.loadMetaLocked()
	if err != nil {
		return Connector{}, err
	}
	secs := m.loadSecretsLocked()

	trimmedSec := strings.TrimSpace(secret)
	if trimmedSec != "" {
		secs[in.ID] = trimmedSec
		in.HasSecret = true
		in.MaskHint = maskSecret(trimmedSec)
		if err := m.saveSecretsLocked(secs); err != nil {
			return Connector{}, err
		}
	} else if existing, ok := secs[in.ID]; ok && existing != "" {
		in.HasSecret = true
		in.MaskHint = maskSecret(existing)
	} else if in.SecretEnv != "" && strings.TrimSpace(os.Getenv(in.SecretEnv)) != "" {
		in.HasSecret = true
		in.MaskHint = "env:" + in.SecretEnv
	}

	replaced := false
	for i := range list {
		if list[i].ID == in.ID {
			if len(in.Meta) == 0 && len(list[i].Meta) > 0 {
				in.Meta = list[i].Meta
			}
			list[i] = in
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, in)
	}
	if err := m.saveMetaLocked(list); err != nil {
		return Connector{}, err
	}
	if m.Logs != nil {
		m.Logs.Emit("INFO", "connectors", in.ID, fmt.Sprintf("Saved %s connector %q (%s)", in.Kind, in.Name, in.ID))
	}
	return in, nil
}

// Remove deletes a connector and its saved secret.
func (m *Manager) Remove(id string) error {
	id = strings.TrimSpace(id)
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.loadMetaLocked()
	if err != nil {
		return err
	}
	var out []Connector
	found := false
	for _, c := range list {
		if c.ID == id {
			found = true
			continue
		}
		out = append(out, c)
	}
	if !found {
		return fmt.Errorf("connector %q not found", id)
	}
	secs := m.loadSecretsLocked()
	delete(secs, id)
	_ = m.saveSecretsLocked(secs)
	return m.saveMetaLocked(out)
}

// Dispatch invokes a connector's HTTP endpoint with stored credentials and returns status/body preview.
func (m *Manager) Dispatch(id string, payload json.RawMessage) (int, string, error) {
	id = strings.TrimSpace(id)
	m.mu.Lock()
	list, err := m.loadMetaLocked()
	secs := m.loadSecretsLocked()
	m.mu.Unlock()
	if err != nil {
		return 0, "", err
	}
	var target *Connector
	for i := range list {
		if list[i].ID == id {
			c := list[i]
			target = &c
			break
		}
	}
	if target == nil {
		return 0, "", fmt.Errorf("connector %q not found", id)
	}
	if !target.Enabled {
		return 0, "", fmt.Errorf("connector %q is disabled", id)
	}
	if target.Endpoint == "" {
		return 0, "", fmt.Errorf("connector %q has no HTTP endpoint configured (use repo_hint/worker dispatch for CLI uploads)", id)
	}

	tok := secs[id]
	if tok == "" && target.SecretEnv != "" {
		tok = strings.TrimSpace(os.Getenv(target.SecretEnv))
	}

	method := target.Method
	if method == "" {
		method = http.MethodPost
	}
	var bodyReader io.Reader
	if method != http.MethodGet && len(payload) > 0 {
		bodyReader = bytes.NewReader(payload)
	}
	req, err := http.NewRequest(method, target.Endpoint, bodyReader)
	if err != nil {
		return 0, "", err
	}
	if bodyReader != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if tok != "" && target.AuthType != "none" {
		if target.AuthType == "header" && target.Header != "" {
			req.Header.Set(target.Header, tok)
		} else {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}

	client := m.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
	preview := strings.TrimSpace(string(raw))
	if m.Logs != nil {
		m.Logs.Emit("INFO", "connectors", target.ID, fmt.Sprintf("Dispatched %s -> HTTP %d", target.Name, resp.StatusCode))
	}
	return resp.StatusCode, preview, nil
}

// ServeHTTP handles /api/demon/connectors/*.
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/demon/connectors"), "/")
	switch {
	case rest == "" && r.Method == http.MethodGet:
		list, err := m.List()
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "connectors": list})

	case (rest == "" || rest == "upsert") && r.Method == http.MethodPost:
		var req struct {
			Connector
			Secret     string `json:"secret"`
			EnabledPtr *bool  `json:"enabled"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
			return
		}
		if req.EnabledPtr == nil {
			req.Connector.Enabled = true
		} else {
			req.Connector.Enabled = *req.EnabledPtr
		}
		saved, err := m.Upsert(req.Connector, req.Secret)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		list, _ := m.List()
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "connector": saved, "connectors": list})

	case rest == "remove" && r.Method == http.MethodPost:
		var req struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil || strings.TrimSpace(req.ID) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "id required"})
			return
		}
		if err := m.Remove(req.ID); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		list, _ := m.List()
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "connectors": list})

	case rest == "dispatch" && r.Method == http.MethodPost:
		var req struct {
			ID      string          `json:"id"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&req); err != nil || strings.TrimSpace(req.ID) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "id required"})
			return
		}
		code, body, err := m.Dispatch(req.ID, req.Payload)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": code < 400, "http_status": code, "response": body})

	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "unknown connectors endpoint"})
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
