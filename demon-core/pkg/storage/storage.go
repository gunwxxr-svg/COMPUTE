// Package storage manages DEAMON's 5TB Google Drive mount (/mnt/demon-drive via rclone),
// local disk headroom on the 1GB Oracle VM, and automated state/account backups.
package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Manager serves /api/demon/storage/ routes.
type Manager struct {
	HomeDir    string
	MountPoint string
}

// NewManager creates a storage manager pointing to DEMON_DRIVE_MOUNT or /mnt/demon-drive.
func NewManager(homeDir string) *Manager {
	mnt := strings.TrimSpace(os.Getenv("DEMON_DRIVE_MOUNT"))
	if mnt == "" {
		mnt = "/mnt/demon-drive"
	}
	return &Manager{HomeDir: homeDir, MountPoint: mnt}
}

// DiskStat holds filesystem capacity metrics.
type DiskStat struct {
	Path       string `json:"path"`
	Exists     bool   `json:"exists"`
	Mounted    bool   `json:"mounted"`
	TotalBytes uint64 `json:"total_bytes"`
	FreeBytes  uint64 `json:"free_bytes"`
	UsedBytes  uint64 `json:"used_bytes"`
}

func statFS(path string) DiskStat {
	st := DiskStat{Path: path}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return st
	}
	st.Exists = true
	var fs unix.Statfs_t
	if err := unix.Statfs(path, &fs); err == nil && fs.Bsize > 0 {
		bsize := uint64(fs.Bsize)
		st.TotalBytes = fs.Blocks * bsize
		st.FreeBytes = fs.Bavail * bsize
		if st.TotalBytes >= fs.Bfree*bsize {
			st.UsedBytes = st.TotalBytes - fs.Bfree*bsize
		}
	}
	if mounts, err := os.ReadFile("/proc/mounts"); err == nil {
		clean := filepath.Clean(path)
		for _, line := range strings.Split(string(mounts), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 && fields[1] == clean {
				st.Mounted = true
				break
			}
		}
	}
	return st
}

// RcloneAbout queries `rclone about <remote>: --json` if configured.
func (m *Manager) RcloneAbout(ctx context.Context) map[string]any {
	remote := strings.TrimSpace(os.Getenv("DEMON_RCLONE_REMOTE"))
	if remote == "" {
		remote = "gdrive:"
	}
	if !strings.HasSuffix(remote, ":") && !strings.Contains(remote, ":") {
		remote += ":"
	}
	bin, err := exec.LookPath("rclone")
	if err != nil {
		return map[string]any{"installed": false}
	}
	cmd := exec.CommandContext(ctx, bin, "about", remote, "--json")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return map[string]any{"installed": true, "remote": remote, "connected": false, "error": err.Error()}
	}
	var parsed map[string]any
	if json.Unmarshal(out.Bytes(), &parsed) != nil {
		return map[string]any{"installed": true, "remote": remote, "connected": false}
	}
	parsed["installed"] = true
	parsed["remote"] = remote
	parsed["connected"] = true
	return parsed
}

// Status returns local VM disk + 5TB Google Drive mount status.
func (m *Manager) Status(ctx context.Context) map[string]any {
	local := statFS(m.HomeDir)
	drive := statFS(m.MountPoint)
	folders := []string{"memory", "artifacts", "repos-cache", "workspace", "backups"}
	readyFolders := map[string]bool{}
	for _, f := range folders {
		if fi, err := os.Stat(filepath.Join(m.MountPoint, f)); err == nil && fi.IsDir() {
			readyFolders[f] = true
		}
	}
	return map[string]any{
		"success":     true,
		"local_disk":  local,
		"drive_mount": drive,
		"folders":     readyFolders,
		"rclone":      m.RcloneAbout(ctx),
	}
}

// EnsureFolders creates DEAMON's standard directories on the mounted Google Drive.
func (m *Manager) EnsureFolders() error {
	for _, f := range []string{"memory", "artifacts", "repos-cache", "workspace", "backups"} {
		if err := os.MkdirAll(filepath.Join(m.MountPoint, f), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// BackupState snapshots agent credentials, memory, and repos registry into /mnt/demon-drive/backups/.
func (m *Manager) BackupState() (string, int, error) {
	if err := m.EnsureFolders(); err != nil {
		return "", 0, err
	}
	stamp := time.Now().UTC().Format("20060102-150405")
	destRoot := filepath.Join(m.MountPoint, "backups", "state-"+stamp)
	if err := os.MkdirAll(destRoot, 0o700); err != nil {
		return "", 0, err
	}
	targets := []string{
		filepath.Join(m.HomeDir, ".gemini", "jetski-standalone-oauth-token"),
		filepath.Join(m.HomeDir, ".gemini", "demon-accounts"),
		filepath.Join(m.HomeDir, ".demon"),
		filepath.Join(m.HomeDir, "COMPUTE", "repos", "repos.yaml"),
	}
	copied := 0
	for _, src := range targets {
		rel, err := filepath.Rel(m.HomeDir, src)
		if err != nil || strings.HasPrefix(rel, "..") {
			rel = filepath.Base(src)
		}
		dst := filepath.Join(destRoot, rel)
		n, err := copyPath(src, dst)
		if err == nil {
			copied += n
		}
	}
	return destRoot, copied, nil
}

func copyPath(src, dst string) (int, error) {
	info, err := os.Lstat(src)
	if err != nil {
		return 0, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return 0, nil
	}
	if info.IsDir() {
		if err := os.MkdirAll(dst, 0o700); err != nil {
			return 0, err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return 0, err
		}
		total := 0
		for _, e := range entries {
			n, err := copyPath(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name()))
			if err == nil {
				total += n
			}
		}
		return total, nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return 0, err
	}
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return 0, err
	}
	return 1, nil
}

// ListFiles lists directory contents safely inside MountPoint.
func (m *Manager) ListFiles(sub string) ([]map[string]any, error) {
	cleanSub := filepath.Clean("/" + strings.TrimSpace(sub))
	target := filepath.Join(m.MountPoint, cleanSub)
	rel, err := filepath.Rel(m.MountPoint, target)
	if err != nil || strings.HasPrefix(rel, "..") {
		return nil, fmt.Errorf("invalid path outside drive mount")
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		return nil, err
	}
	var list []map[string]any
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		list = append(list, map[string]any{
			"name":     e.Name(),
			"is_dir":   e.IsDir(),
			"size":     info.Size(),
			"modified": info.ModTime().UTC().Format(time.RFC3339),
		})
	}
	sort.Slice(list, func(i, j int) bool {
		di, _ := list[i]["is_dir"].(bool)
		dj, _ := list[j]["is_dir"].(bool)
		if di != dj {
			return di
		}
		return strings.ToLower(fmt.Sprint(list[i]["name"])) < strings.ToLower(fmt.Sprint(list[j]["name"]))
	})
	return list, nil
}

// ServeHTTP handles /api/demon/storage/ routes.
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/demon/storage"), "/")
	switch {
	case (rest == "" || rest == "status") && r.Method == http.MethodGet:
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		writeJSON(w, http.StatusOK, m.Status(ctx))

	case rest == "files" && r.Method == http.MethodGet:
		files, err := m.ListFiles(r.URL.Query().Get("path"))
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error(), "mount": m.MountPoint})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "mount": m.MountPoint, "files": files})

	case rest == "backup" && r.Method == http.MethodPost:
		dest, count, err := m.BackupState()
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "destination": dest, "files_copied": count})

	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "unknown storage endpoint"})
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
