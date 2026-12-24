// Package selfaware generates DEAMON's live architecture, VM hardware, 20-repo, and 5TB Drive
// context document so both Main Agent and Subagents have accurate situational awareness.
package selfaware

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"demon-agent/pkg/buildinfo"
	"demon-agent/pkg/cluster"
	"demon-agent/pkg/repos"
	"demon-agent/pkg/storage"
)

//go:embed architecture.md
var baseBlueprint string

// Manager serves /api/demon/context and syncs ~/.demon/DEMON_SYSTEM.md.
type Manager struct {
	HomeDir      string
	WorkspaceDir string
	Port         string
	Repos        *repos.Manager
	Cluster      *cluster.Manager
	Storage      *storage.Manager
	ExtraContext func() string
}

// NewManager creates a self-awareness context manager.
func NewManager(homeDir, workspaceDir, port string, r *repos.Manager, c *cluster.Manager, s *storage.Manager) *Manager {
	return &Manager{
		HomeDir:      homeDir,
		WorkspaceDir: workspaceDir,
		Port:         port,
		Repos:        r,
		Cluster:      c,
		Storage:      s,
	}
}

// BuildContext renders the full live markdown blueprint with current VM memory, 20-repo state, and paths.
func (m *Manager) BuildContext() string {
	host, _ := os.Hostname()
	mem := cluster.ReadMemStats()
	driveMount := "/mnt/demon-drive"
	if m.Storage != nil && m.Storage.MountPoint != "" {
		driveMount = m.Storage.MountPoint
	}

	var b strings.Builder
	b.WriteString(strings.TrimSpace(baseBlueprint))
	b.WriteString("\n\n## Live Runtime Snapshot\n")
	b.WriteString(fmt.Sprintf("- **Generated:** %s\n", time.Now().UTC().Format(time.RFC3339)))
	b.WriteString(fmt.Sprintf("- **Version:** `%s` (`%s/%s`)\n", buildinfo.Version(), runtime.GOOS, runtime.GOARCH))
	b.WriteString(fmt.Sprintf("- **Host:** `%s` | **Local API:** `http://127.0.0.1:%s`\n", host, m.Port))
	b.WriteString(fmt.Sprintf("- **Home:** `%s` | **Workspace:** `%s` | **Drive:** `%s`\n", m.HomeDir, m.WorkspaceDir, driveMount))
	b.WriteString(fmt.Sprintf("- **Memory:** RAM %d MB free / %d MB total | Swap %d MB free / %d MB total\n",
		mem.RAMAvailMB, mem.RAMTotalMB, mem.SwapFreeMB, mem.SwapTotalMB))
	if vm2 := strings.TrimSpace(os.Getenv("VM2_HOST")); vm2 != "" {
		b.WriteString(fmt.Sprintf("- **VM-2 Clone Peer:** `%s`\n", vm2))
	} else {
		b.WriteString("- **VM-2 Clone Peer:** not yet configured (`VM2_HOST` unset)\n")
	}

	if m.ExtraContext != nil {
		if extra := strings.TrimSpace(m.ExtraContext()); extra != "" {
			b.WriteString("\n")
			b.WriteString(extra)
			b.WriteString("\n")
		}
	}

	if m.Repos != nil {
		if entries, err := m.Repos.Load(); err == nil {
			b.WriteString("\n## Registered Repositories (20-Repo Control)\n")
			for _, e := range entries {
				status := "placeholder"
				if e.Configured {
					status = "active"
					if !e.TokenPresent {
						status = "missing-token"
					}
				}
				b.WriteString(fmt.Sprintf("- **%s** (`%s`, `%s`, `%s`, `%s`): %s — %s\n",
					e.ID, e.Name, e.Account, e.Role, status, e.URL, e.Mission))
			}
		}
	}
	return b.String()
}

// SyncFile writes ~/.demon/DEMON_SYSTEM.md cleanly for agents to reference.
func (m *Manager) SyncFile() (string, error) {
	dir := filepath.Join(m.HomeDir, ".demon")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	target := filepath.Join(dir, "DEMON_SYSTEM.md")
	return target, os.WriteFile(target, []byte(m.BuildContext()), 0o600)
}

// ServeHTTP handles GET /api/demon/context and POST /api/demon/context/sync.
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodPost {
		path, err := m.SyncFile()
		if err != nil {
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "path": path, "markdown": m.BuildContext()})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"success":  true,
		"markdown": m.BuildContext(),
	})
}
