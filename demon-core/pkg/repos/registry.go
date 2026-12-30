// Package repos manages DEAMON's 20-repository & 2-GitHub-account registry,
// resolving access tokens securely from environment or /etc/demon/secrets.env without committing secrets.
package repos

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// RepoEntry describes one repository slot managed by DEAMON.
type RepoEntry struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	URL            string `json:"url"`
	OwnerRepo      string `json:"owner_repo"`
	Account        string `json:"account"`
	Branch         string `json:"branch"`
	Role           string `json:"role"`
	ComputeEnabled bool   `json:"compute_enabled"`
	Workflow       string `json:"workflow"`
	TokenEnv       string `json:"token_env"`
	Mission        string `json:"mission"`
	Configured     bool   `json:"configured"`
	TokenPresent   bool   `json:"token_present"`
	LocalPath      string `json:"local_path,omitempty"`
	LocalCloned    bool   `json:"local_cloned"`
}

// Manager serves /api/demon/repos/ and resolves GitHub credentials per repo/account.
type Manager struct {
	HomeDir      string
	WorkspaceDir string
	FileOverride string
	mu           sync.Mutex
}

// NewManager constructs a repository registry manager.
func NewManager(homeDir, workspaceDir string) *Manager {
	return &Manager{
		HomeDir:      homeDir,
		WorkspaceDir: workspaceDir,
	}
}

// RegistryPath resolves the active repos.yaml file location.
func (m *Manager) RegistryPath() string {
	if p := strings.TrimSpace(m.FileOverride); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("DEMON_REPOS_FILE")); p != "" {
		return p
	}
	candidates := []string{
		filepath.Join(m.WorkspaceDir, "repos", "repos.yaml"),
		filepath.Join(m.HomeDir, "COMPUTE", "repos", "repos.yaml"),
		filepath.Join(m.HomeDir, ".demon", "repos.yaml"),
		"/opt/demon/repos/repos.yaml",
	}
	for _, c := range candidates {
		if c != "" {
			if _, err := os.Stat(c); err == nil {
				return c
			}
		}
	}
	if m.WorkspaceDir != "" {
		return filepath.Join(m.WorkspaceDir, "repos", "repos.yaml")
	}
	return filepath.Join(m.HomeDir, ".demon", "repos.yaml")
}

// ParseOwnerRepo extracts "owner/repo" from a GitHub HTTPS or SSH URL.
func ParseOwnerRepo(rawURL string) string {
	u := strings.TrimSpace(rawURL)
	if u == "" || strings.Contains(u, "OWNER/REPO_") {
		return ""
	}
	u = strings.TrimSuffix(u, ".git")
	if strings.HasPrefix(u, "git@github.com:") {
		return strings.TrimPrefix(u, "git@github.com:")
	}
	if parsed, err := url.Parse(u); err == nil && strings.Contains(strings.ToLower(parsed.Host), "github.com") {
		parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
		if len(parts) >= 2 {
			return parts[0] + "/" + parts[1]
		}
	}
	return ""
}

// Load reads and enriches all repository entries from repos.yaml.
func (m *Manager) Load() ([]RepoEntry, error) {
	path := m.RegistryPath()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	entries := parseReposYAML(string(data))
	secrets := m.loadSecretsMap()
	for i := range entries {
		m.enrich(&entries[i], secrets)
	}
	return entries, nil
}

func (m *Manager) enrich(e *RepoEntry, secrets map[string]string) {
	if e.Branch == "" {
		e.Branch = "main"
	}
	if e.Account == "" {
		e.Account = "acct1"
	}
	if e.Workflow == "" {
		e.Workflow = "demon-compute-worker.yml"
	}
	e.OwnerRepo = ParseOwnerRepo(e.URL)
	e.Configured = e.OwnerRepo != ""
	e.TokenPresent = resolveSecret(e.TokenEnv, e.Account, secrets) != ""
	if e.Name != "" && m.HomeDir != "" {
		p := filepath.Join(m.HomeDir, "projects", e.Name)
		e.LocalPath = p
		if st, err := os.Stat(filepath.Join(p, ".git")); err == nil && st.IsDir() {
			e.LocalCloned = true
		}
	}
}

// ResolveToken returns the GitHub token for a given repository entry without caching it in git config.
func (m *Manager) ResolveToken(e RepoEntry) string {
	return resolveSecret(e.TokenEnv, e.Account, m.loadSecretsMap())
}

// Find looks up a repo entry by ID, Name, or OwnerRepo ("owner/repo").
func (m *Manager) Find(query string) (RepoEntry, error) {
	entries, err := m.Load()
	if err != nil {
		return RepoEntry{}, err
	}
	q := strings.TrimSpace(query)
	for _, e := range entries {
		if strings.EqualFold(e.ID, q) || strings.EqualFold(e.Name, q) || (e.OwnerRepo != "" && strings.EqualFold(e.OwnerRepo, q)) {
			return e, nil
		}
	}
	return RepoEntry{}, fmt.Errorf("repository %q not found in registry", query)
}

func (m *Manager) loadSecretsMap() map[string]string {
	out := map[string]string{}
	files := []string{
		"/etc/demon/secrets.env",
		filepath.Join(m.HomeDir, ".demon", "secrets.env"),
		filepath.Join(filepath.Dir(m.RegistryPath()), "secrets.env"),
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			if k != "" && v != "" && !strings.HasPrefix(v, "ghp_replace_") {
				out[k] = v
			}
		}
	}
	return out
}

func resolveSecret(tokenEnv, account string, fileMap map[string]string) string {
	var keys []string
	if tokenEnv != "" {
		keys = append(keys, tokenEnv)
	}
	acct := strings.ToLower(strings.TrimSpace(account))
	switch {
	case acct == "" || acct == "acct1" || acct == "account1":
		keys = append(keys, "GH_TOKEN_ACCT1")
	case strings.HasPrefix(acct, "acct"):
		keys = append(keys, "GH_TOKEN_ACCT"+strings.TrimPrefix(acct, "acct"))
	case strings.HasPrefix(acct, "account"):
		keys = append(keys, "GH_TOKEN_ACCT"+strings.TrimPrefix(acct, "account"))
	default:
		keys = append(keys, "GH_TOKEN_"+strings.ToUpper(acct), "GH_TOKEN_ACCT1")
	}
	keys = append(keys, "GH_TOKEN", "GITHUB_TOKEN")

	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" && !strings.HasPrefix(v, "ghp_replace_") {
			return v
		}
		if v := strings.TrimSpace(fileMap[k]); v != "" {
			return v
		}
	}
	return ""
}

// Upsert inserts or updates a repository entry in repos.yaml (unlimited entries).
func (m *Manager) Upsert(entry RepoEntry) ([]RepoEntry, error) {
	if strings.TrimSpace(entry.ID) == "" {
		slug := strings.TrimSpace(entry.Name)
		if slug == "" {
			slug = ParseOwnerRepo(entry.URL)
		}
		if slug == "" {
			slug = fmt.Sprintf("repo-%d", time.Now().Unix()%100000)
		}
		slug = strings.NewReplacer("/", "-", " ", "-", "_", "-").Replace(strings.ToLower(slug))
		entry.ID = "repo-" + strings.Trim(slug, "-")
	}
	if strings.TrimSpace(entry.Name) == "" {
		if or := ParseOwnerRepo(entry.URL); or != "" {
			entry.Name = filepath.Base(or)
		} else {
			entry.Name = entry.ID
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	path := m.RegistryPath()
	var entries []RepoEntry
	if raw, err := os.ReadFile(path); err == nil {
		entries = parseReposYAML(string(raw))
	}
	replaced := false
	for i := range entries {
		if strings.EqualFold(entries[i].ID, entry.ID) {
			entries[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		entries = append(entries, entry)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(formatReposYAML(entries)), 0o644); err != nil {
		return nil, err
	}
	secrets := m.loadSecretsMap()
	for i := range entries {
		m.enrich(&entries[i], secrets)
	}
	return entries, nil
}

// Delete removes a repository entry by ID, Name, or owner/repo.
func (m *Manager) Delete(query string) ([]RepoEntry, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, errors.New("id is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	path := m.RegistryPath()
	var entries []RepoEntry
	if raw, err := os.ReadFile(path); err == nil {
		entries = parseReposYAML(string(raw))
	}
	filtered := make([]RepoEntry, 0, len(entries))
	removed := false
	for _, e := range entries {
		if !removed && (strings.EqualFold(e.ID, q) || strings.EqualFold(e.Name, q) || strings.EqualFold(ParseOwnerRepo(e.URL), q)) {
			removed = true
			continue
		}
		filtered = append(filtered, e)
	}
	if !removed {
		return nil, fmt.Errorf("repository %q not found", query)
	}
	if err := os.WriteFile(path, []byte(formatReposYAML(filtered)), 0o644); err != nil {
		return nil, err
	}
	secrets := m.loadSecretsMap()
	for i := range filtered {
		m.enrich(&filtered[i], secrets)
	}
	return filtered, nil
}

// SyncRepo clones or pulls a registered repository into ~/projects/<name> using an ephemeral GIT_ASKPASS helper.
func (m *Manager) SyncRepo(ctx context.Context, query string) (string, error) {
	entry, err := m.Find(query)
	if err != nil {
		return "", err
	}
	if !entry.Configured {
		return "", fmt.Errorf("repo %s has placeholder URL %q; configure a real GitHub URL first", entry.ID, entry.URL)
	}
	targetDir := entry.LocalPath
	if targetDir == "" {
		targetDir = filepath.Join(m.HomeDir, "projects", entry.Name)
	}
	if err := os.MkdirAll(filepath.Dir(targetDir), 0o755); err != nil {
		return "", err
	}

	env := os.Environ()
	env = append(env, "GIT_TERMINAL_PROMPT=0")
	if tok := m.ResolveToken(entry); tok != "" {
		askpass, err := writeAskPass(tok)
		if err != nil {
			return "", err
		}
		defer os.Remove(askpass)
		env = append(env, "GIT_ASKPASS="+askpass, "DEMON_GIT_TOKEN="+tok)
	}

	var args []string
	var cmdDir string
	if st, err := os.Stat(filepath.Join(targetDir, ".git")); err == nil && st.IsDir() {
		cmdDir = targetDir
		args = []string{"pull", "--ff-only", "origin", entry.Branch}
	} else {
		args = []string{"clone", "--branch", entry.Branch, entry.URL, targetDir}
	}

	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = cmdDir
	cmd.Env = env
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err = cmd.Run()
	return strings.TrimSpace(buf.String()), err
}

func writeAskPass(token string) (string, error) {
	f, err := os.CreateTemp("", "demon-askpass-*.sh")
	if err != nil {
		return "", err
	}
	script := "#!/bin/sh\ncase \"$1\" in\n  *Username*) printf 'x-access-token\\n' ;;\n  *) printf '%s\\n' \"$DEMON_GIT_TOKEN\" ;;\nesac\n"
	if _, err := f.WriteString(script); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", err
	}
	_ = f.Chmod(0o700)
	_ = f.Close()
	_ = token // token passes via DEMON_GIT_TOKEN env, never written into script file
	return f.Name(), nil
}

// ServeHTTP handles /api/demon/repos/ routes.
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/demon/repos"), "/")
	switch {
	case rest == "" && r.Method == http.MethodGet:
		entries, err := m.Load()
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error(), "path": m.RegistryPath()})
			return
		}
		configured, ready := 0, 0
		for _, e := range entries {
			if e.Configured {
				configured++
			}
			if e.TokenPresent {
				ready++
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"success":    true,
			"path":       m.RegistryPath(),
			"total":      len(entries),
			"configured": configured,
			"tokens_ok":  ready,
			"repos":      entries,
		})

	case rest == "upsert" && r.Method == http.MethodPost:
		var req RepoEntry
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON body"})
			return
		}
		entries, err := m.Upsert(req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "repos": entries})

	case rest == "sync" && r.Method == http.MethodPost:
		var req struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil || strings.TrimSpace(req.ID) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "id is required"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		out, err := m.SyncRepo(ctx, req.ID)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error(), "output": out})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "output": out})

	case rest == "remove" && r.Method == http.MethodPost:
		var req struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil || strings.TrimSpace(req.ID) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "id is required"})
			return
		}
		entries, err := m.Delete(req.ID)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "repos": entries})

	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "unknown repos endpoint"})
	}
}

func parseReposYAML(src string) []RepoEntry {
	var out []RepoEntry
	var cur *RepoEntry
	for _, raw := range strings.Split(src, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || line == "repos:" {
			continue
		}
		if strings.HasPrefix(line, "- ") {
			if cur != nil {
				out = append(out, *cur)
			}
			cur = &RepoEntry{ComputeEnabled: true}
			line = strings.TrimSpace(strings.TrimPrefix(line, "- "))
		}
		if cur == nil {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "id":
			cur.ID = v
		case "name":
			cur.Name = v
		case "url":
			cur.URL = v
		case "account":
			cur.Account = v
		case "branch":
			cur.Branch = v
		case "role":
			cur.Role = v
		case "compute_enabled":
			if b, err := strconv.ParseBool(v); err == nil {
				cur.ComputeEnabled = b
			}
		case "workflow":
			cur.Workflow = v
		case "token_env":
			cur.TokenEnv = v
		case "mission":
			cur.Mission = v
		}
	}
	if cur != nil {
		out = append(out, *cur)
	}
	return out
}

func formatReposYAML(entries []RepoEntry) string {
	var b strings.Builder
	b.WriteString("# DEAMON Unlimited Repository Registry\nrepos:\n")
	for _, e := range entries {
		b.WriteString(fmt.Sprintf("  - id: %s\n", e.ID))
		b.WriteString(fmt.Sprintf("    name: %s\n", e.Name))
		b.WriteString(fmt.Sprintf("    url: %s\n", e.URL))
		b.WriteString(fmt.Sprintf("    account: %s\n", e.Account))
		b.WriteString(fmt.Sprintf("    branch: %s\n", e.Branch))
		b.WriteString(fmt.Sprintf("    role: %s\n", e.Role))
		b.WriteString(fmt.Sprintf("    compute_enabled: %t\n", e.ComputeEnabled))
		b.WriteString(fmt.Sprintf("    workflow: %s\n", e.Workflow))
		b.WriteString(fmt.Sprintf("    token_env: %s\n", e.TokenEnv))
		b.WriteString(fmt.Sprintf("    mission: %s\n\n", strings.ReplaceAll(e.Mission, "\n", " ")))
	}
	return b.String()
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
