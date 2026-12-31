// Package cluster coordinates the 2-VM Oracle Free Tier topology (VM-1 production brain
// and VM-2 canary clone), providing RAM/swap telemetry, clone sync, canary self-upgrade, and rollback.
package cluster

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"demon-agent/pkg/buildinfo"
	"demon-agent/pkg/repos"
)

// MemStats represents Linux RAM and swap usage in megabytes.
type MemStats struct {
	RAMTotalMB  int64 `json:"ram_total_mb"`
	RAMAvailMB  int64 `json:"ram_avail_mb"`
	SwapTotalMB int64 `json:"swap_total_mb"`
	SwapFreeMB  int64 `json:"swap_free_mb"`
}

// Manager serves /api/demon/cluster/ routes.
type Manager struct {
	HomeDir string
	Repos   *repos.Manager
	APIBase string
	Client  *http.Client
	mu      sync.Mutex
	lastLog string
}

// NewManager creates a 2-VM cluster controller.
func NewManager(homeDir string, repoMgr *repos.Manager) *Manager {
	return &Manager{
		HomeDir: homeDir,
		Repos:   repoMgr,
		APIBase: "https://api.github.com",
		Client:  &http.Client{Timeout: 25 * time.Second},
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// ReadMemStats parses /proc/meminfo into MB values.
func ReadMemStats() MemStats {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return MemStats{}
	}
	return parseMemInfo(string(raw))
}

func parseMemInfo(raw string) MemStats {
	var m MemStats
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		kb, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		mb := kb / 1024
		switch fields[0] {
		case "MemTotal:":
			m.RAMTotalMB = mb
		case "MemAvailable:":
			m.RAMAvailMB = mb
		case "SwapTotal:":
			m.SwapTotalMB = mb
		case "SwapFree:":
			m.SwapFreeMB = mb
		}
	}
	return m
}

func readUptimeSec() float64 {
	raw, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(fields[0], 64)
	return v
}

func (m *Manager) vm2Config() (host, port, user, sshKey string) {
	host = envOr("VM2_HOST", "")
	port = envOr("VM2_PORT", "1234")
	user = envOr("VM2_USER", "ubuntu")
	sshKey = envOr("VM2_SSH_KEY", "/etc/demon/vm2_ed25519")
	return
}

// ProbeVM2 checks whether the clone VM's demon health endpoint responds.
func (m *Manager) ProbeVM2(ctx context.Context) map[string]any {
	host, port, user, key := m.vm2Config()
	if host == "" {
		return map[string]any{"configured": false, "online": false}
	}
	target := "http://" + net.JoinHostPort(host, port) + "/api/health"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return map[string]any{"configured": true, "host": host, "online": false, "error": err.Error()}
	}
	resp, err := m.Client.Do(req)
	if err != nil {
		return map[string]any{"configured": true, "host": host, "user": user, "ssh_key": key, "online": false, "error": err.Error()}
	}
	defer resp.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body)
	return map[string]any{
		"configured": true,
		"host":       host,
		"port":       port,
		"user":       user,
		"online":     resp.StatusCode == http.StatusOK,
		"health":     body,
	}
}

// Status returns combined VM-1 + VM-2 telemetry.
func (m *Manager) Status(ctx context.Context) map[string]any {
	hostname, _ := os.Hostname()
	role := envOr("DEMON_NODE_ROLE", "prod-vm1")
	m.mu.Lock()
	lastLog := m.lastLog
	m.mu.Unlock()
	return map[string]any{
		"success": true,
		"vm1": map[string]any{
			"role":       role,
			"hostname":   hostname,
			"os":         runtime.GOOS,
			"arch":       runtime.GOARCH,
			"version":    buildinfo.Version(),
			"uptime_sec": readUptimeSec(),
			"memory":     ReadMemStats(),
		},
		"vm2":      m.ProbeVM2(ctx),
		"last_log": lastLog,
	}
}

func (m *Manager) sshArgs(key, user, host string) []string {
	args := []string{
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "ConnectTimeout=10",
	}
	if key != "" {
		if _, err := os.Stat(key); err == nil {
			args = append(args, "-i", key)
		}
	}
	args = append(args, user+"@"+host)
	return args
}

// CloneSync pulls the latest branch onto VM-2 over SSH so VM-2 stays mirrored with VM-1.
func (m *Manager) CloneSync(ctx context.Context) (string, error) {
	host, _, user, key := m.vm2Config()
	if host == "" {
		return "", fmt.Errorf("VM2_HOST is not configured in /etc/demon/secrets.env")
	}
	branch := envOr("DEMON_SELF_BRANCH", "Deamon")
	remoteCmd := fmt.Sprintf(
		"set -e; if [ -d ~/COMPUTE/.git ]; then git -C ~/COMPUTE fetch origin && git -C ~/COMPUTE checkout %s && git -C ~/COMPUTE pull --ff-only origin %s; fi",
		branch, branch,
	)
	args := append(m.sshArgs(key, user, host), remoteCmd)
	cmd := exec.CommandContext(ctx, "ssh", args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	msg := strings.TrimSpace(out.String())
	m.setLog(msg)
	return msg, err
}

// SelfUpgrade downloads the latest linux/amd64 artifact built by GitHub Actions, validates it on VM-2 first,
// then atomically swaps VM-1's binary keeping /opt/demon/demon.prev for instant rollback.
func (m *Manager) SelfUpgrade(ctx context.Context, assetURL string) (map[string]any, error) {
	selfRepo := envOr("DEMON_SELF_REPO", "gunwxxr-svg/COMPUTE")
	tok := ""
	if m.Repos != nil {
		if entry, err := m.Repos.Find(selfRepo); err == nil {
			tok = m.Repos.ResolveToken(entry)
		}
	}
	if tok == "" {
		tok = envOr("GH_TOKEN_ACCT1", envOr("GH_TOKEN", ""))
	}

	stagingDir := filepath.Join(m.HomeDir, ".demon", "staging")
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		return nil, err
	}
	stagedBin := filepath.Join(stagingDir, "demon-new")
	if err := m.downloadArtifactOrRelease(ctx, selfRepo, tok, assetURL, stagedBin); err != nil {
		m.setLog("download failed: " + err.Error())
		return nil, err
	}
	if err := os.Chmod(stagedBin, 0o755); err != nil {
		return nil, err
	}

	// Verify local `--mode-json` before pushing anywhere
	verifyCmd := exec.CommandContext(ctx, stagedBin, "--mode-json")
	if out, err := verifyCmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("staged binary self-check failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}

	// Canary stage & test on VM-2 if configured
	host, _, user, key := m.vm2Config()
	canaryNote := "vm2 skipped (VM2_HOST not set)"
	if host != "" {
		scpArgs := []string{"-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=accept-new"}
		if key != "" {
			if _, err := os.Stat(key); err == nil {
				scpArgs = append(scpArgs, "-i", key)
			}
		}
		scpArgs = append(scpArgs, stagedBin, user+"@"+host+":/tmp/demon-canary")
		if out, err := exec.CommandContext(ctx, "scp", scpArgs...).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("scp to VM-2 failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		canaryScript := "chmod +x /tmp/demon-canary && /tmp/demon-canary --mode-json && sudo mv /tmp/demon-canary /opt/demon/demon && sudo ln -sf /opt/demon/demon /usr/local/bin/demon && sudo systemctl restart demon && sleep 3 && curl -fsS http://127.0.0.1:1234/api/health"
		sshArgs := append(m.sshArgs(key, user, host), canaryScript)
		if out, err := exec.CommandContext(ctx, "ssh", sshArgs...).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("VM-2 canary verification failed (VM-1 untouched): %v (%s)", err, strings.TrimSpace(string(out)))
		}
		canaryNote = "VM-2 canary passed & restarted cleanly"
	}

	// Promote on VM-1 with backup
	liveBin := envOr("DEMON_LIVE_BIN", "/opt/demon/demon")
	prevBin := liveBin + ".prev"
	if _, err := os.Stat(liveBin); err == nil {
		_ = copyFile(liveBin, prevBin)
	}
	if err := copyFile(stagedBin, liveBin+".tmp"); err != nil {
		return nil, fmt.Errorf("stage live binary failed: %w", err)
	}
	_ = os.Chmod(liveBin+".tmp", 0o755)
	if err := os.Rename(liveBin+".tmp", liveBin); err != nil {
		return nil, fmt.Errorf("atomic swap failed: %w", err)
	}
	// Ensure global `demon` command in /usr/local/bin always points to the upgraded binary.
	_ = os.Remove("/usr/local/bin/demon")
	if err := os.Symlink(liveBin, "/usr/local/bin/demon"); err != nil {
		_ = exec.Command("sudo", "ln", "-sf", liveBin, "/usr/local/bin/demon").Run()
	}

	// Schedule detached systemd restart so HTTP response completes first
	_ = exec.Command("sh", "-c", "sleep 1 && sudo systemctl restart demon >/dev/null 2>&1 &").Start()
	m.setLog("upgrade promoted: " + canaryNote)
	return map[string]any{
		"success": true,
		"canary":  canaryNote,
		"binary":  liveBin,
		"backup":  prevBin,
		"note":    "VM-1 restarting via systemd in 1s",
	}, nil
}

// Rollback restores /opt/demon/demon.prev and restarts demon.service.
func (m *Manager) Rollback() error {
	liveBin := envOr("DEMON_LIVE_BIN", "/opt/demon/demon")
	prevBin := liveBin + ".prev"
	if _, err := os.Stat(prevBin); err != nil {
		return fmt.Errorf("no previous binary at %s", prevBin)
	}
	if err := copyFile(prevBin, liveBin+".tmp"); err != nil {
		return err
	}
	_ = os.Chmod(liveBin+".tmp", 0o755)
	if err := os.Rename(liveBin+".tmp", liveBin); err != nil {
		return err
	}
	_ = exec.Command("sh", "-c", "sleep 1 && sudo systemctl restart demon >/dev/null 2>&1 &").Start()
	m.setLog("rolled back to " + prevBin)
	return nil
}

func (m *Manager) downloadArtifactOrRelease(ctx context.Context, selfRepo, token, explicitURL, dest string) error {
	dlURL := strings.TrimSpace(explicitURL)
	if dlURL == "" {
		// Fetch latest successful GitHub Actions artifact named "demon-linux-amd64"
		base := strings.TrimRight(m.APIBase, "/")
		artAPI := fmt.Sprintf("%s/repos/%s/actions/artifacts?name=demon-linux-amd64&per_page=1", base, selfRepo)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, artAPI, nil)
		if err != nil {
			return err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := m.Client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		var parsed struct {
			Artifacts []struct {
				ArchiveDownloadURL string `json:"archive_download_url"`
			} `json:"artifacts"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil || len(parsed.Artifacts) == 0 {
			return fmt.Errorf("no demon-linux-amd64 artifact found in %s", selfRepo)
		}
		dlURL = parsed.Artifacts[0].ArchiveDownloadURL
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := m.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("download returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 128<<20))
	if err != nil {
		return err
	}
	// If it's a GitHub Actions artifact zip, extract the binary inside
	if len(raw) >= 4 && raw[0] == 'P' && raw[1] == 'K' {
		zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			return err
		}
		for _, f := range zr.File {
			if !f.FileInfo().IsDir() {
				rc, err := f.Open()
				if err != nil {
					return err
				}
				out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
				if err != nil {
					rc.Close()
					return err
				}
				_, err = io.Copy(out, rc)
				rc.Close()
				out.Close()
				return err
			}
		}
		return fmt.Errorf("artifact zip contained no binary")
	}
	return os.WriteFile(dest, raw, 0o755)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func (m *Manager) setLog(s string) {
	m.mu.Lock()
	m.lastLog = time.Now().UTC().Format(time.RFC3339) + " " + s
	m.mu.Unlock()
}

// ServeHTTP handles /api/demon/cluster/ routes.
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/demon/cluster"), "/")
	switch {
	case (rest == "" || rest == "status") && r.Method == http.MethodGet:
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		writeJSON(w, http.StatusOK, m.Status(ctx))

	case rest == "clone-sync" && r.Method == http.MethodPost:
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		out, err := m.CloneSync(ctx)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error(), "output": out})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "output": out})

	case rest == "upgrade" && r.Method == http.MethodPost:
		var req struct {
			AssetURL string `json:"asset_url"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req)
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Minute)
		defer cancel()
		res, err := m.SelfUpgrade(ctx, req.AssetURL)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)

	case rest == "rollback" && r.Method == http.MethodPost:
		if err := m.Rollback(); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": "rolling back to previous binary"})

	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "unknown cluster endpoint"})
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
