// Package pool implements DEAMON's Unified Multi-Account Pool, isolated per-account
// $HOME sandboxes, and automatic quota-exhaustion failover across all agent providers.
package pool

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"demon-agent/pkg/logs"
)

var safeIDRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// Account represents one pooled login/API credential for any supported provider.
type Account struct {
	ID            string            `json:"id"`
	Provider      string            `json:"provider"` // agy | opencode | gemini | codex | dsh | claude | custom | github
	Kind          string            `json:"kind,omitempty"` // oauth | api_key | custom
	Label         string            `json:"label"`
	Email         string            `json:"email,omitempty"`
	Model         string            `json:"model,omitempty"`
	BaseURL       string            `json:"base_url,omitempty"`
	CustomAPIKind string            `json:"custom_api_kind,omitempty"` // openai | anthropic | gemini
	EnvVars       map[string]string `json:"env_vars,omitempty"`
	TokenJSON     json.RawMessage   `json:"token_json,omitempty"`
	Priority      int               `json:"priority"`
	Enabled       bool              `json:"enabled"`
	CooldownUntil int64             `json:"cooldown_until,omitempty"`
	QuotaResetAt  string            `json:"quota_reset_at,omitempty"`
	LastUsedAt    int64             `json:"last_used_at,omitempty"`
	QuotaHits     int               `json:"quota_hits,omitempty"`
	SuccessCount  int               `json:"success_count,omitempty"`
	LastError     string            `json:"last_error,omitempty"`
}

// PublicAccount is the safe redacted view returned by HTTP APIs and DEAMON App.
type PublicAccount struct {
	ID              string   `json:"id"`
	Provider        string   `json:"provider"`
	Kind            string   `json:"kind,omitempty"`
	Label           string   `json:"label"`
	Email           string   `json:"email,omitempty"`
	Model           string   `json:"model,omitempty"`
	BaseURL         string   `json:"base_url,omitempty"`
	CustomAPIKind   string   `json:"custom_api_kind,omitempty"`
	EnvKeys         []string `json:"env_keys,omitempty"`
	HasTokenJSON    bool     `json:"has_token_json"`
	SecretMasked    string   `json:"secret_masked,omitempty"`
	Priority        int      `json:"priority"`
	Enabled         bool     `json:"enabled"`
	Status          string   `json:"status"` // ready | cooldown | disabled
	CooldownLeftSec int64    `json:"cooldown_left_sec"`
	QuotaResetAt    string   `json:"quota_reset_at,omitempty"`
	LastUsedAt      int64    `json:"last_used_at,omitempty"`
	QuotaHits       int      `json:"quota_hits"`
	SuccessCount    int      `json:"success_count"`
	LastError       string   `json:"last_error,omitempty"`
}

// Manager manages ~/.demon/account_pool.json and isolated per-account sandboxes.
type Manager struct {
	HomeDir string
	Logs    *logs.Hub
	mu      sync.Mutex
	nowFn   func() time.Time
}

// NewManager creates an account pool manager under HomeDir/.demon.
func NewManager(homeDir string, logHub *logs.Hub) *Manager {
	return &Manager{
		HomeDir: homeDir,
		Logs:    logHub,
		nowFn:   time.Now,
	}
}

func (m *Manager) poolPath() string {
	return filepath.Join(m.HomeDir, ".demon", "account_pool.json")
}

func (m *Manager) sandboxRoot() string {
	return filepath.Join(m.HomeDir, ".demon", "sandboxes")
}

func sanitizeID(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	s = safeIDRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-.")
	if s == "" {
		return "acct"
	}
	return s
}

func maskSecret(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 8 {
		if s == "" {
			return ""
		}
		return "••••"
	}
	return s[:4] + "…" + s[len(s)-4:]
}

func (m *Manager) loadLocked() ([]Account, error) {
	raw, err := os.ReadFile(m.poolPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, nil
	}
	var list []Account
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	return list, nil
}

func (m *Manager) saveLocked(list []Account) error {
	path := m.poolPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".pool-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func normalizeProvider(p string) string {
	p = strings.ToLower(strings.TrimSpace(p))
	switch p {
	case "antigravity":
		return "agy"
	case "claude-code":
		return "claude"
	case "deepseek", "deepseek-harness":
		return "dsh"
	case "google", "google-gemini":
		return "gemini"
	case "custom-api", "openai-compatible":
		return "custom"
	default:
		return p
	}
}

func (m *Manager) importAGYLocked(list []Account) ([]Account, int) {
	geminiDir := filepath.Join(m.HomeDir, ".gemini")
	byID := make(map[string]int, len(list))
	for i, a := range list {
		byID[a.ID] = i
	}
	imported := 0

	ingest := func(raw []byte, fallbackLabel string) {
		var parsed map[string]any
		if json.Unmarshal(raw, &parsed) != nil {
			return
		}
		tokObj := parsed
		if inner, ok := parsed["token"].(map[string]any); ok {
			if _, hasRT := inner["refresh_token"]; hasRT {
				// Live jetski token format
				tokObj = parsed
			} else if _, hasEmail := parsed["email"]; hasEmail {
				// Saved wrapper {name, email, token: {...}}
				tokObj = inner
			}
		}
		email, _ := tokObj["id_token_email"].(string)
		if email == "" {
			email, _ = parsed["email"].(string)
		}
		email = strings.TrimSpace(email)
		if email == "" {
			sum := sha256.Sum256(raw)
			email = "agy-" + hex.EncodeToString(sum[:4])
		}
		// Ensure refresh/access token exists
		innerTok, _ := tokObj["token"].(map[string]any)
		if innerTok == nil {
			return
		}
		rt, _ := innerTok["refresh_token"].(string)
		at, _ := innerTok["access_token"].(string)
		if rt == "" && at == "" {
			return
		}
		delete(tokObj, "writer_id")
		cleanBytes, err := json.Marshal(tokObj)
		if err != nil {
			return
		}
		id := "agy-" + sanitizeID(email)
		label := email
		if fallbackLabel != "" && !strings.Contains(fallbackLabel, email) {
			label = email + " (" + fallbackLabel + ")"
		}
		if idx, exists := byID[id]; exists {
			list[idx].TokenJSON = cleanBytes
			if list[idx].Email == "" {
				list[idx].Email = email
			}
			return
		}
		acc := Account{
			ID:        id,
			Provider:  "agy",
			Label:     label,
			Email:     email,
			TokenJSON: cleanBytes,
			Priority:  10,
			Enabled:   true,
		}
		byID[id] = len(list)
		list = append(list, acc)
		imported++
	}

	if entries, err := os.ReadDir(filepath.Join(geminiDir, "demon-accounts")); err == nil {
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
				continue
			}
			if raw, rerr := os.ReadFile(filepath.Join(geminiDir, "demon-accounts", ent.Name())); rerr == nil {
				ingest(raw, strings.TrimSuffix(ent.Name(), ".json"))
			}
		}
	}
	if raw, err := os.ReadFile(filepath.Join(geminiDir, "jetski-standalone-oauth-token")); err == nil {
		ingest(raw, "live")
	}
	return list, imported
}

// ImportExistingAGY scans ~/.gemini/demon-accounts and jetski-standalone-oauth-token into the pool.
func (m *Manager) ImportExistingAGY() (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.loadLocked()
	if err != nil {
		return 0, err
	}
	updated, n := m.importAGYLocked(list)
	if n > 0 || len(updated) != len(list) {
		if err := m.saveLocked(updated); err != nil {
			return n, err
		}
		if n > 0 && m.Logs != nil {
			m.Logs.Emit("INFO", "pool", "", fmt.Sprintf("Synced %d AGY account(s) into quota pool", n))
		}
	}
	return n, nil
}

// CaptureLocal snapshots existing local CLI credentials (AGY, Claude, Codex, OpenCode) into the pool.
func (m *Manager) CaptureLocal() (int, error) {
	total := 0
	if n, err := m.ImportExistingAGY(); err == nil {
		total += n
	}

	type probe struct {
		provider string
		id       string
		label    string
		path     string
	}
	probes := []probe{
		{provider: "claude", id: "claude-local", label: "Claude Local (~/.claude.json)", path: filepath.Join(m.HomeDir, ".claude.json")},
		{provider: "codex", id: "codex-local", label: "Codex Local (~/.codex/auth.json)", path: filepath.Join(m.HomeDir, ".codex", "auth.json")},
		{provider: "opencode", id: "opencode-local", label: "OpenCode Local (auth.json)", path: filepath.Join(m.HomeDir, ".local", "share", "opencode", "auth.json")},
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.loadLocked()
	if err != nil {
		return total, err
	}
	byID := make(map[string]bool, len(list))
	for _, a := range list {
		byID[a.ID] = true
	}
	for _, p := range probes {
		if byID[p.id] {
			continue
		}
		raw, err := os.ReadFile(p.path)
		if err != nil || len(strings.TrimSpace(string(raw))) < 2 {
			continue
		}
		if !json.Valid(raw) {
			continue
		}
		list = append(list, Account{
			ID:        p.id,
			Provider:  p.provider,
			Label:     p.label,
			TokenJSON: json.RawMessage(raw),
			Priority:  10,
			Enabled:   true,
		})
		byID[p.id] = true
		total++
	}
	if total > 0 {
		if err := m.saveLocked(list); err != nil {
			return total, err
		}
		if m.Logs != nil {
			m.Logs.Emit("INFO", "pool", "", fmt.Sprintf("Captured %d local CLI credential(s) into pool", total))
		}
	}
	return total, nil
}

// Upsert adds or updates a pooled account.
func (m *Manager) Upsert(a Account, apiKey, envKeyName string) (PublicAccount, error) {
	a.Provider = normalizeProvider(a.Provider)
	if a.Provider == "" {
		return PublicAccount{}, fmt.Errorf("provider required (agy, opencode, gemini, codex, dsh, claude, custom, github)")
	}
	if a.Label == "" {
		a.Label = a.Email
	}
	if a.Label == "" {
		a.Label = a.ID
	}
	if a.Label == "" {
		a.Label = a.Provider + "-account"
	}
	if a.ID == "" {
		seed := a.Email
		if seed == "" {
			seed = a.Label
		}
		a.ID = a.Provider + "-" + sanitizeID(seed)
	} else {
		a.ID = sanitizeID(a.ID)
	}
	if a.Priority == 0 {
		a.Priority = 10
	}
	if a.Kind == "" {
		if strings.TrimSpace(apiKey) != "" || len(a.EnvVars) > 0 {
			if a.Provider == "custom" || strings.TrimSpace(a.BaseURL) != "" {
				a.Kind = "custom"
			} else {
				a.Kind = "api_key"
			}
		} else {
			a.Kind = "oauth"
		}
	}
	if a.Provider == "gemini" && a.Model == "" {
		a.Model = "gemini-2.5-flash"
	}
	if a.Provider == "custom" && a.CustomAPIKind == "" {
		a.CustomAPIKind = "openai"
	}
	if a.EnvVars == nil {
		a.EnvVars = map[string]string{}
	}
	if k := strings.TrimSpace(apiKey); k != "" {
		envName := strings.TrimSpace(envKeyName)
		if envName == "" {
			envName = inferEnvVarName(a.Provider, k)
		}
		a.EnvVars[envName] = k
		if a.Provider == "opencode" && envKeyName == "" && envName != "OPENCODE_API_KEY" {
			a.EnvVars["OPENCODE_API_KEY"] = k
		}
		if a.Provider == "gemini" {
			a.EnvVars["GOOGLE_API_KEY"] = k
		}
	}
	if len(a.TokenJSON) > 0 && !json.Valid(a.TokenJSON) {
		return PublicAccount{}, fmt.Errorf("token_json is not valid JSON")
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.loadLocked()
	if err != nil {
		return PublicAccount{}, err
	}
	replaced := false
	for i := range list {
		if list[i].ID == a.ID {
			if len(a.TokenJSON) == 0 {
				a.TokenJSON = list[i].TokenJSON
			}
			if len(a.EnvVars) == 0 {
				a.EnvVars = list[i].EnvVars
			}
			if a.BaseURL == "" {
				a.BaseURL = list[i].BaseURL
			}
			if a.CustomAPIKind == "" {
				a.CustomAPIKind = list[i].CustomAPIKind
			}
			a.SuccessCount = list[i].SuccessCount
			a.QuotaHits = list[i].QuotaHits
			a.LastUsedAt = list[i].LastUsedAt
			list[i] = a
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, a)
	}
	if err := m.saveLocked(list); err != nil {
		return PublicAccount{}, err
	}
	if a.Provider == "agy" && len(a.TokenJSON) > 0 {
		m.syncAGYDiskFilesLocked(a)
	}
	if m.Logs != nil {
		m.Logs.Emit("INFO", "pool", "", fmt.Sprintf("Saved pooled account %s (%s)", a.ID, a.Provider))
	}
	return toPublic(a, m.nowFn().Unix()), nil
}

func (m *Manager) syncAGYDiskFilesLocked(a Account) {
	gemDir := filepath.Join(m.HomeDir, ".gemini")
	accDir := filepath.Join(gemDir, "demon-accounts")
	if err := os.MkdirAll(accDir, 0o700); err != nil {
		return
	}
	var parsed map[string]any
	if err := json.Unmarshal(a.TokenJSON, &parsed); err != nil || parsed == nil {
		return
	}
	email := strings.TrimSpace(a.Email)
	if email == "" {
		if e, ok := parsed["id_token_email"].(string); ok {
			email = strings.TrimSpace(e)
		}
	}
	livePath := filepath.Join(gemDir, "jetski-standalone-oauth-token")
	if _, err := os.Stat(livePath); os.IsNotExist(err) {
		_ = os.WriteFile(livePath, a.TokenJSON, 0o600)
	}
	if email != "" {
		safeName := strings.Map(func(r rune) rune {
			switch {
			case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '@' || r == '.' || r == '_' || r == '-':
				return r
			case r >= 'A' && r <= 'Z':
				return r + ('a' - 'A')
			default:
				return '_'
			}
		}, email)
		savedPath := filepath.Join(accDir, safeName+".json")
		if _, err := os.Stat(savedPath); os.IsNotExist(err) {
			nowMs := m.nowFn().UnixMilli()
			wrapper := map[string]any{
				"name":    email,
				"email":   email,
				"savedAt": nowMs,
				"usedAt":  nowMs,
				"token":   parsed,
			}
			if raw, err := json.MarshalIndent(wrapper, "", "  "); err == nil {
				_ = os.WriteFile(savedPath, raw, 0o600)
			}
		}
	}
}

func inferEnvVarName(provider, key string) string {
	switch provider {
	case "claude", "anthropic":
		return "ANTHROPIC_API_KEY"
	case "gemini":
		return "GEMINI_API_KEY"
	case "codex", "openai":
		return "OPENAI_API_KEY"
	case "dsh", "deepseek":
		return "DEEPSEEK_API_KEY"
	case "openrouter":
		return "OPENROUTER_API_KEY"
	case "groq":
		return "GROQ_API_KEY"
	case "xai":
		return "XAI_API_KEY"
	case "github":
		return "GH_TOKEN"
	case "opencode", "custom":
		switch {
		case strings.HasPrefix(key, "sk-ant-"):
			return "ANTHROPIC_API_KEY"
		case strings.HasPrefix(key, "sk-or-"):
			return "OPENROUTER_API_KEY"
		case strings.HasPrefix(key, "gsk_"):
			return "GROQ_API_KEY"
		case strings.HasPrefix(key, "AIza"):
			return "GEMINI_API_KEY"
		case strings.HasPrefix(key, "xai-"):
			return "XAI_API_KEY"
		default:
			if provider == "opencode" {
				return "OPENAI_API_KEY"
			}
			return "API_KEY"
		}
	default:
		return "API_KEY"
	}
}

// Remove deletes a pooled account and cleans its isolated sandbox directory.
func (m *Manager) Remove(id string) error {
	id = strings.TrimSpace(id)
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.loadLocked()
	if err != nil {
		return err
	}
	out := make([]Account, 0, len(list))
	found := false
	for _, a := range list {
		if a.ID == id {
			found = true
			continue
		}
		out = append(out, a)
	}
	if !found {
		return fmt.Errorf("account %q not found", id)
	}
	if err := m.saveLocked(out); err != nil {
		return err
	}
	_ = os.RemoveAll(filepath.Join(m.sandboxRoot(), sanitizeID(id)))
	return nil
}

// Summary returns provider readiness counts (total, ready, cooldown).
func (m *Manager) Summary() map[string]map[string]int {
	accs, _ := m.List("")
	out := map[string]map[string]int{}
	for _, a := range accs {
		st, ok := out[a.Provider]
		if !ok {
			st = map[string]int{"total": 0, "ready": 0, "cooldown": 0, "disabled": 0}
			out[a.Provider] = st
		}
		st["total"]++
		st[a.Status]++
	}
	return out
}

// List returns redacted account views, auto-syncing AGY logins and clearing expired cooldowns.
func (m *Manager) List(provider string) ([]PublicAccount, error) {
	provider = normalizeProvider(provider)
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.loadLocked()
	if err != nil {
		return nil, err
	}
	if updated, n := m.importAGYLocked(list); n > 0 {
		list = updated
		_ = m.saveLocked(list)
	}
	now := m.nowFn().Unix()
	changed := false
	for i := range list {
		if list[i].CooldownUntil > 0 && list[i].CooldownUntil <= now {
			list[i].CooldownUntil = 0
			changed = true
		}
	}
	if changed {
		_ = m.saveLocked(list)
	}

	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Provider != list[j].Provider {
			return list[i].Provider < list[j].Provider
		}
		if list[i].Priority != list[j].Priority {
			return list[i].Priority < list[j].Priority
		}
		return list[i].LastUsedAt < list[j].LastUsedAt
	})

	out := make([]PublicAccount, 0, len(list))
	for _, a := range list {
		if provider != "" && a.Provider != provider {
			continue
		}
		out = append(out, toPublic(a, now))
	}
	return out, nil
}

func toPublic(a Account, now int64) PublicAccount {
	status := "ready"
	var left int64
	if !a.Enabled {
		status = "disabled"
	} else if a.CooldownUntil > now {
		status = "cooldown"
		left = a.CooldownUntil - now
	}
	keys := make([]string, 0, len(a.EnvVars))
	masked := ""
	for k, v := range a.EnvVars {
		keys = append(keys, k)
		if masked == "" && v != "" {
			masked = maskSecret(v)
		}
	}
	sort.Strings(keys)
	return PublicAccount{
		ID:              a.ID,
		Provider:        a.Provider,
		Kind:            a.Kind,
		Label:           a.Label,
		Email:           a.Email,
		Model:           a.Model,
		BaseURL:         a.BaseURL,
		CustomAPIKind:   a.CustomAPIKind,
		EnvKeys:         keys,
		HasTokenJSON:    len(a.TokenJSON) > 0,
		SecretMasked:    masked,
		Priority:        a.Priority,
		Enabled:         a.Enabled,
		Status:          status,
		CooldownLeftSec: left,
		QuotaResetAt:    a.QuotaResetAt,
		LastUsedAt:      a.LastUsedAt,
		QuotaHits:       a.QuotaHits,
		SuccessCount:    a.SuccessCount,
		LastError:       a.LastError,
	}
}

// PickNext chooses the healthiest ready account (or preferredID if specified and enabled) and marks LastUsedAt
// so parallel tasks automatically fan out across separate accounts instead of colliding on one.
func (m *Manager) PickNext(provider, preferredID string, exclude map[string]bool) (*Account, error) {
	provider = normalizeProvider(provider)
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.loadLocked()
	if err != nil {
		return nil, err
	}
	if provider == "agy" {
		if updated, n := m.importAGYLocked(list); n > 0 {
			list = updated
			_ = m.saveLocked(list)
		}
	}
	now := m.nowFn().Unix()
	bestIdx := -1
	for i := range list {
		a := &list[i]
		if provider != "" && a.Provider != provider {
			continue
		}
		if a.CooldownUntil > 0 && a.CooldownUntil <= now {
			a.CooldownUntil = 0
		}
		if !a.Enabled || exclude[a.ID] {
			continue
		}
		if preferredID != "" {
			if a.ID == preferredID {
				bestIdx = i
				break
			}
			continue
		}
		if a.CooldownUntil > now {
			continue
		}
		if bestIdx == -1 {
			bestIdx = i
			continue
		}
		cur := list[bestIdx]
		if a.Priority < cur.Priority || (a.Priority == cur.Priority && a.LastUsedAt < cur.LastUsedAt) {
			bestIdx = i
		}
	}
	if bestIdx == -1 {
		return nil, nil
	}
	list[bestIdx].LastUsedAt = now
	_ = m.saveLocked(list)
	chosen := list[bestIdx]
	return &chosen, nil
}

// MarkResult updates account stats and enters cooldown if quotaExhausted is true.
func (m *Manager) MarkResult(id string, quotaExhausted bool, cooldownMinutes int, errMsg string) {
	if id == "" {
		return
	}
	if cooldownMinutes <= 0 {
		cooldownMinutes = 15
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.loadLocked()
	if err != nil {
		return
	}
	for i := range list {
		if list[i].ID != id {
			continue
		}
		if quotaExhausted {
			resetAt := m.nowFn().Add(time.Duration(cooldownMinutes) * time.Minute)
			list[i].QuotaHits++
			list[i].CooldownUntil = resetAt.Unix()
			list[i].QuotaResetAt = resetAt.UTC().Format(time.RFC3339)
			list[i].LastError = errMsg
		} else if errMsg != "" {
			list[i].LastError = errMsg
		} else {
			list[i].SuccessCount++
			list[i].LastError = ""
			list[i].QuotaResetAt = ""
		}
		_ = m.saveLocked(list)
		return
	}
}

// ResetCooldown clears cooldown timers for one account (or all accounts when id == "").
func (m *Manager) ResetCooldown(id string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.loadLocked()
	if err != nil {
		return 0
	}
	count := 0
	for i := range list {
		if id != "" && list[i].ID != id {
			continue
		}
		if list[i].CooldownUntil > 0 || list[i].LastError != "" {
			list[i].CooldownUntil = 0
			list[i].LastError = ""
			count++
		}
	}
	if count > 0 {
		_ = m.saveLocked(list)
		if m.Logs != nil {
			m.Logs.Emit("INFO", "pool", "", fmt.Sprintf("Cleared cooldown on %d account(s)", count))
		}
	}
	return count
}

// PrepareSandboxEnv materializes an isolated $HOME sandbox with this account's credentials so parallel
// subagents never overwrite each other's tokens.
func (m *Manager) PrepareSandboxEnv(acc *Account, baseEnv []string) (env []string, sandboxHome string, err error) {
	if acc == nil {
		return baseEnv, "", nil
	}
	sandboxHome = filepath.Join(m.sandboxRoot(), sanitizeID(acc.ID))
	for _, sub := range []string{
		".gemini",
		".codex",
		".config",
		".cache",
		filepath.Join(".local", "share", "opencode"),
		".demon",
	} {
		if err := os.MkdirAll(filepath.Join(sandboxHome, sub), 0o700); err != nil {
			return nil, "", err
		}
	}

	// Keep DEMON_SYSTEM.md reachable inside sandbox ~/.demon without linking account_pool.json itself.
	sysSrc := filepath.Join(m.HomeDir, ".demon", "DEMON_SYSTEM.md")
	sysDst := filepath.Join(sandboxHome, ".demon", "DEMON_SYSTEM.md")
	if _, statErr := os.Stat(sysSrc); statErr == nil {
		_ = os.Remove(sysDst)
		_ = os.Symlink(sysSrc, sysDst)
	}

	// Share non-secret OpenCode custom provider & MCP definitions inside each OpenCode sandbox.
	if acc.Provider == "opencode" {
		for _, fname := range []string{"custom_providers.json", "mcp_servers.json", "disabled_mcp.json", "disabled_skills.json"} {
			src := filepath.Join(m.HomeDir, ".local", "share", "opencode", fname)
			dst := filepath.Join(sandboxHome, ".local", "share", "opencode", fname)
			if _, serr := os.Stat(src); serr == nil {
				_ = os.Remove(dst)
				_ = os.Symlink(src, dst)
			}
		}
	}

	if len(acc.TokenJSON) > 0 {
		var tokTarget string
		switch acc.Provider {
		case "agy":
			tokTarget = filepath.Join(sandboxHome, ".gemini", "jetski-standalone-oauth-token")
		case "codex":
			tokTarget = filepath.Join(sandboxHome, ".codex", "auth.json")
		case "claude":
			tokTarget = filepath.Join(sandboxHome, ".claude.json")
		case "opencode":
			tokTarget = filepath.Join(sandboxHome, ".local", "share", "opencode", "auth.json")
		}
		if tokTarget != "" {
			if err := os.WriteFile(tokTarget, acc.TokenJSON, 0o600); err != nil {
				return nil, "", err
			}
		}
	}

	kv := make(map[string]string, len(baseEnv)+len(acc.EnvVars)+8)
	for _, e := range baseEnv {
		if idx := strings.IndexByte(e, '='); idx > 0 {
			kv[e[:idx]] = e[idx+1:]
		}
	}
	// Ensure user-installed CLI tools remain discoverable even when HOME points to the sandbox.
	extraPaths := []string{
		filepath.Join(m.HomeDir, ".local", "bin"),
		filepath.Join(m.HomeDir, ".opencode", "bin"),
		filepath.Join(m.HomeDir, ".local", "share", "dsh", "node_modules", ".bin"),
	}
	kv["PATH"] = strings.Join(append(extraPaths, kv["PATH"]), string(os.PathListSeparator))
	kv["HOME"] = sandboxHome
	kv["XDG_CONFIG_HOME"] = filepath.Join(sandboxHome, ".config")
	kv["XDG_DATA_HOME"] = filepath.Join(sandboxHome, ".local", "share")
	kv["XDG_CACHE_HOME"] = filepath.Join(sandboxHome, ".cache")
	kv["DEMON_REAL_HOME"] = m.HomeDir
	kv["DEMON_ACCOUNT_ID"] = acc.ID
	kv["DEMON_ACCOUNT_LABEL"] = acc.Label
	if strings.TrimSpace(acc.BaseURL) != "" {
		kv["DEMON_CUSTOM_BASE_URL"] = strings.TrimSpace(acc.BaseURL)
		kv["OPENAI_BASE_URL"] = strings.TrimSpace(acc.BaseURL)
	}
	if strings.TrimSpace(acc.CustomAPIKind) != "" {
		kv["DEMON_CUSTOM_API_KIND"] = strings.TrimSpace(acc.CustomAPIKind)
	}
	for k, v := range acc.EnvVars {
		if strings.TrimSpace(k) != "" {
			kv[k] = v
		}
	}
	if gk := kv["GEMINI_API_KEY"]; gk != "" && kv["GOOGLE_API_KEY"] == "" {
		kv["GOOGLE_API_KEY"] = gk
	}

	out := make([]string, 0, len(kv))
	for k, v := range kv {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out, sandboxHome, nil
}

var quotaPatterns = []string{
	"rate_limit_exceeded",
	"rate limit exceeded",
	"rate limit reached",
	"too many requests",
	"resource_exhausted",
	"resource exhausted",
	"quota exceeded",
	"exceeded your current quota",
	"insufficient_quota",
	"insufficient balance",
	"credit balance is too low",
	"billing hard limit",
	"usage limit reached",
	"daily limit",
	"overloaded_error",
	"http 429",
	"status 429",
	"status: 429",
	"error 429",
	" 429 ",
}

// DetectQuotaError inspects process exit status & output tail for provider quota/rate-limit signals.
func DetectQuotaError(exitCode int, output string) (bool, string) {
	if exitCode == 0 {
		return false, ""
	}
	tail := output
	if len(tail) > 8192 {
		tail = tail[len(tail)-8192:]
	}
	lower := strings.ToLower(tail)
	for _, pat := range quotaPatterns {
		if strings.Contains(lower, pat) {
			return true, "detected provider quota/rate-limit (" + strings.TrimSpace(pat) + ")"
		}
	}
	return false, ""
}

// ServeHTTP handles /api/demon/pool routes.
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/demon/pool"), "/")
	switch {
	case rest == "" && r.Method == http.MethodGet:
		provider := r.URL.Query().Get("provider")
		list, err := m.List(provider)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"success":  true,
			"accounts": list,
			"summary":  m.Summary(),
		})

	case rest == "upsert" && r.Method == http.MethodPost:
		var req struct {
			Account
			EnabledPtr *bool  `json:"enabled"`
			APIKey     string `json:"api_key"`
			EnvKeyName string `json:"env_key_name"`
			TokenText  string `json:"token_text"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
			return
		}
		if len(req.TokenJSON) == 0 && strings.TrimSpace(req.TokenText) != "" {
			req.TokenJSON = json.RawMessage(strings.TrimSpace(req.TokenText))
		}
		if req.EnabledPtr == nil {
			req.Account.Enabled = true
		} else {
			req.Account.Enabled = *req.EnabledPtr
		}
		pub, err := m.Upsert(req.Account, req.APIKey, req.EnvKeyName)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "account": pub, "summary": m.Summary()})

	case rest == "import-agy" && r.Method == http.MethodPost:
		n, err := m.ImportExistingAGY()
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		list, _ := m.List("")
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "imported": n, "accounts": list, "summary": m.Summary()})

	case rest == "capture" && r.Method == http.MethodPost:
		n, err := m.CaptureLocal()
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		list, _ := m.List("")
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "captured": n, "accounts": list, "summary": m.Summary()})

	case rest == "reset-cooldown" && r.Method == http.MethodPost:
		var req struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req)
		n := m.ResetCooldown(strings.TrimSpace(req.ID))
		list, _ := m.List("")
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "reset": n, "accounts": list, "summary": m.Summary()})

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
		list, _ := m.List("")
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "accounts": list, "summary": m.Summary()})

	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "unknown pool endpoint"})
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
