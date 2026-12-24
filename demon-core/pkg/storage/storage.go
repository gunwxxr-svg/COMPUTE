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

func (m *Manager) rcloneRemote() (remoteRoot, remoteBase string) {
	raw := strings.TrimSpace(os.Getenv("DEMON_RCLONE_REMOTE"))
	if raw == "" {
		raw = "gdrive:DEAMON"
	}
	if !strings.Contains(raw, ":") {
		raw += ":"
	}
	colon := strings.Index(raw, ":")
	remoteRoot = raw[:colon+1]
	remoteBase = strings.TrimRight(raw, "/")
	return remoteRoot, remoteBase
}

func (m *Manager) apiMode(drive DiskStat) bool {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("DEMON_DRIVE_MODE")), "api") {
		return true
	}
	if drive.Mounted {
		return false
	}
	if m.MountPoint != "/mnt/demon-drive" {
		return false
	}
	_, err := exec.LookPath("rclone")
	return err == nil
}

// RcloneAbout queries `rclone about <remote>: --json` if configured.
func (m *Manager) RcloneAbout(ctx context.Context) map[string]any {
	remoteRoot, remoteBase := m.rcloneRemote()
	bin, err := exec.LookPath("rclone")
	if err != nil {
		return map[string]any{"installed": false}
	}
	cmd := exec.CommandContext(ctx, bin, "about", remoteRoot, "--json")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return map[string]any{"installed": true, "remote": remoteBase, "connected": false, "error": err.Error()}
	}
	var parsed map[string]any
	if json.Unmarshal(out.Bytes(), &parsed) != nil {
		return map[string]any{"installed": true, "remote": remoteBase, "connected": false}
	}
	parsed["installed"] = true
	parsed["remote"] = remoteBase
	parsed["connected"] = true
	return parsed
}

// Status returns local VM disk + 5TB Google Drive status (FUSE mount or API mode).
func (m *Manager) Status(ctx context.Context) map[string]any {
	local := statFS(m.HomeDir)
	drive := statFS(m.MountPoint)
	rcloneInfo := m.RcloneAbout(ctx)
	mode := "mount"
	if m.apiMode(drive) {
		mode = "api"
		if connected, _ := rcloneInfo["connected"].(bool); connected {
			drive.Mounted = true
			if tot, ok := rcloneInfo["total"].(float64); ok && tot > 0 {
				drive.TotalBytes = uint64(tot)
			}
			if free, ok := rcloneInfo["free"].(float64); ok && free >= 0 {
				drive.FreeBytes = uint64(free)
			}
			if used, ok := rcloneInfo["used"].(float64); ok && used >= 0 {
				drive.UsedBytes = uint64(used)
			}
		}
	}
	folders := []string{"memory", "artifacts", "repos-cache", "workspace", "backups", "daily"}
	readyFolders := map[string]bool{}
	for _, f := range folders {
		if fi, err := os.Stat(filepath.Join(m.MountPoint, f)); err == nil && fi.IsDir() {
			readyFolders[f] = true
		}
	}
	return map[string]any{
		"success":     true,
		"mode":        mode,
		"local_disk":  local,
		"drive_mount": drive,
		"folders":     readyFolders,
		"rclone":      rcloneInfo,
	}
}

// EnsureFolders creates DEAMON's standard directories on the mounted Google Drive.
func (m *Manager) EnsureFolders() error {
	for _, f := range []string{"memory", "artifacts", "repos-cache", "workspace", "backups", "daily"} {
		if err := os.MkdirAll(filepath.Join(m.MountPoint, f), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// BackupState snapshots agent credentials, memory, and repos registry into Drive (mount or direct rclone API).
func (m *Manager) BackupState() (string, int, error) {
	stamp := time.Now().UTC().Format("20060102-150405")
	targets := []string{
		filepath.Join(m.HomeDir, ".gemini", "jetski-standalone-oauth-token"),
		filepath.Join(m.HomeDir, ".gemini", "demon-accounts"),
		filepath.Join(m.HomeDir, ".demon"),
		filepath.Join(m.HomeDir, "COMPUTE", "repos", "repos.yaml"),
	}

	if m.apiMode(statFS(m.MountPoint)) {
		bin, err := exec.LookPath("rclone")
		if err != nil {
			return "", 0, fmt.Errorf("rclone not installed")
		}
		stageDir, err := os.MkdirTemp("", "demon-backup-*")
		if err != nil {
			return "", 0, err
		}
		defer os.RemoveAll(stageDir)
		copied := 0
		for _, src := range targets {
			rel, err := filepath.Rel(m.HomeDir, src)
			if err != nil || strings.HasPrefix(rel, "..") {
				rel = filepath.Base(src)
			}
			n, err := copyPath(src, filepath.Join(stageDir, rel))
			if err == nil {
				copied += n
			}
		}
		_, remoteBase := m.rcloneRemote()
		destRemote := strings.TrimRight(remoteBase, "/") + "/backups/state-" + stamp
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, bin, "copy", stageDir, destRemote, "--tpslimit", "8").CombinedOutput()
		if err != nil {
			return "", 0, fmt.Errorf("rclone backup failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		return destRemote, copied, nil
	}

	if err := m.EnsureFolders(); err != nil {
		return "", 0, err
	}
	destRoot := filepath.Join(m.MountPoint, "backups", "state-"+stamp)
	if err := os.MkdirAll(destRoot, 0o700); err != nil {
		return "", 0, err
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
			if e.Name() == "sandboxes" || e.Name() == "staging" {
				continue
			}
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

// ListFiles lists directory contents safely inside MountPoint or via lightweight rclone lsjson in API mode.
func (m *Manager) ListFiles(sub string) ([]map[string]any, error) {
	cleanSub := filepath.Clean("/" + strings.TrimSpace(sub))
	target := filepath.Join(m.MountPoint, cleanSub)
	rel, err := filepath.Rel(m.MountPoint, target)
	if err != nil || strings.HasPrefix(rel, "..") {
		return nil, fmt.Errorf("invalid path outside drive mount")
	}

	if m.apiMode(statFS(m.MountPoint)) {
		return m.listViaRclone(strings.TrimPrefix(filepath.ToSlash(cleanSub), "/"))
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
	sortFiles(list)
	return list, nil
}

func (m *Manager) listViaRclone(relPath string) ([]map[string]any, error) {
	bin, err := exec.LookPath("rclone")
	if err != nil {
		return nil, fmt.Errorf("rclone not installed")
	}
	_, remoteBase := m.rcloneRemote()
	target := remoteBase
	if relPath != "" && relPath != "." {
		target = strings.TrimRight(remoteBase, "/") + "/" + strings.TrimLeft(relPath, "/")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "lsjson", target).Output()
	if err != nil {
		return nil, err
	}
	var raw []struct {
		Name    string `json:"Name"`
		Size    int64  `json:"Size"`
		ModTime string `json:"ModTime"`
		IsDir   bool   `json:"IsDir"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, err
	}
	list := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		list = append(list, map[string]any{
			"name":     item.Name,
			"is_dir":   item.IsDir,
			"size":     item.Size,
			"modified": item.ModTime,
		})
	}
	sortFiles(list)
	return list, nil
}

func sortFiles(list []map[string]any) {
	sort.Slice(list, func(i, j int) bool {
		di, _ := list[i]["is_dir"].(bool)
		dj, _ := list[j]["is_dir"].(bool)
		if di != dj {
			return di
		}
		return strings.ToLower(fmt.Sprint(list[i]["name"])) < strings.ToLower(fmt.Sprint(list[j]["name"]))
	})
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
