package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ProjectWorkspace links a dedicated VM folder under ~/projects/<name> with a matching Google Drive folder.
type ProjectWorkspace struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	DriveFolder string `json:"drive_folder,omitempty"`
	DriveLinked bool   `json:"drive_linked"`
	Note        string `json:"note,omitempty"`
	CreatedAt   string `json:"created_at,omitempty"`
}

func (m *Manager) projectLinksPath() string {
	return filepath.Join(m.HomeDir, ".demon", "project_links.json")
}

func (m *Manager) loadProjectLinksLocked() map[string]ProjectWorkspace {
	out := map[string]ProjectWorkspace{}
	raw, err := os.ReadFile(m.projectLinksPath())
	if err != nil {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

func (m *Manager) saveProjectLinksLocked(links map[string]ProjectWorkspace) error {
	if err := os.MkdirAll(filepath.Dir(m.projectLinksPath()), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(links, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.projectLinksPath(), raw, 0o600)
}

func sanitizeProjectDirName(name string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(name) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('-')
		}
	}
	res := strings.Trim(b.String(), "-_")
	if res == "" {
		return "project-" + fmt.Sprintf("%d", time.Now().Unix()%10000)
	}
	return res
}

// CreateProject creates ~/projects/<name>, initializes ~/projects/<name>/drive and .demon-project.json,
// and ensures a matching Google Drive folder via `rclone mkdir` when gdrive remote is configured.
func (m *Manager) CreateProject(name, driveFolder string) (ProjectWorkspace, error) {
	clean := sanitizeProjectDirName(name)
	baseProjects := filepath.Join(m.HomeDir, "projects")
	projPath := filepath.Join(baseProjects, clean)
	if err := os.MkdirAll(projPath, 0o755); err != nil {
		return ProjectWorkspace{}, fmt.Errorf("create project folder failed: %w", err)
	}
	localDriveDir := filepath.Join(projPath, "drive")
	_ = os.MkdirAll(localDriveDir, 0o755)

	df := strings.TrimSpace(driveFolder)
	if df == "" {
		df = "gdrive:DEAMON/" + clean
	}

	driveLinked := false
	note := "VM project folder ready; configure rclone gdrive: to sync Drive folder automatically"
	if rcloneBin, err := exec.LookPath("rclone"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		remOut, remErr := exec.CommandContext(ctx, rcloneBin, "listremotes").Output()
		remotePrefix := strings.SplitN(df, ":", 2)[0] + ":"
		if remErr == nil && strings.Contains(string(remOut), remotePrefix) {
			if mkErr := exec.CommandContext(ctx, rcloneBin, "mkdir", df).Run(); mkErr == nil {
				driveLinked = true
				note = "Created VM folder + Google Drive folder " + df
			} else {
				note = fmt.Sprintf("VM folder ready; Drive mkdir failed: %v", mkErr)
			}
		}
		cancel()
	}

	entry := ProjectWorkspace{
		ID:          strings.ToLower(clean),
		Name:        strings.TrimSpace(name),
		Path:        projPath,
		DriveFolder: df,
		DriveLinked: driveLinked,
		Note:        note,
		CreatedAt:   m.nowFn().UTC().Format(time.RFC3339),
	}
	if entry.Name == "" {
		entry.Name = clean
	}

	metaRaw, _ := json.MarshalIndent(entry, "", "  ")
	_ = os.WriteFile(filepath.Join(projPath, ".demon-project.json"), metaRaw, 0o644)

	m.mu.Lock()
	links := m.loadProjectLinksLocked()
	links[entry.Path] = entry
	_ = m.saveProjectLinksLocked(links)
	m.mu.Unlock()
	return entry, nil
}

// ListProjects lists all directories in ~/projects with Drive link metadata.
func (m *Manager) ListProjects() ([]ProjectWorkspace, error) {
	baseProjects := filepath.Join(m.HomeDir, "projects")
	_ = os.MkdirAll(baseProjects, 0o755)
	entries, err := os.ReadDir(baseProjects)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	links := m.loadProjectLinksLocked()
	m.mu.Unlock()

	var list []ProjectWorkspace
	for _, de := range entries {
		if !de.IsDir() || strings.HasPrefix(de.Name(), ".") {
			continue
		}
		p := filepath.Join(baseProjects, de.Name())
		pw, ok := links[p]
		if !ok {
			pw = ProjectWorkspace{
				ID:          strings.ToLower(de.Name()),
				Name:        de.Name(),
				Path:        p,
				DriveFolder: "gdrive:DEAMON/" + de.Name(),
			}
		}
		list = append(list, pw)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list, nil
}

// ProjectForPath returns project metadata matching a given workspace path (if any).
func (m *Manager) ProjectForPath(path string) (ProjectWorkspace, bool) {
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" || clean == "." {
		return ProjectWorkspace{}, false
	}
	m.mu.Lock()
	links := m.loadProjectLinksLocked()
	m.mu.Unlock()
	if pw, ok := links[clean]; ok {
		return pw, true
	}
	baseProjects := filepath.Clean(filepath.Join(m.HomeDir, "projects"))
	if filepath.Dir(clean) == baseProjects {
		name := filepath.Base(clean)
		return ProjectWorkspace{
			ID:          strings.ToLower(name),
			Name:        name,
			Path:        clean,
			DriveFolder: "gdrive:DEAMON/" + name,
		}, true
	}
	return ProjectWorkspace{}, false
}

// ServeProjects handles GET /api/demon/projects and POST /api/demon/projects/create.
func (m *Manager) ServeProjects(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/demon/projects"), "/")
	if rest == "create" || r.Method == http.MethodPost {
		var req struct {
			Name        string `json:"name"`
			DriveFolder string `json:"drive_folder"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil || strings.TrimSpace(req.Name) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "project name required"})
			return
		}
		proj, err := m.CreateProject(req.Name, req.DriveFolder)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		list, _ := m.ListProjects()
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "project": proj, "projects": list})
		return
	}
	list, err := m.ListProjects()
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "projects": list})
}

// ServeProactive returns recent proactive Boss check-ins / Ask-X prompts and running status.
func (m *Manager) ServeProactive(w http.ResponseWriter, r *http.Request) {
	boss := m.GetBossConfig()
	msgs := m.GetThread("deamon-boss")
	var latestAsk *ThreadMessage
	var questions []ThreadMessage
	for i := len(msgs) - 1; i >= 0; i-- {
		tm := msgs[i]
		if tm.From == "agent" && strings.TrimSpace(tm.Content) != "" {
			if latestAsk == nil {
				cp := tm
				latestAsk = &cp
			}
			if strings.Contains(tm.Content, "[ASK X]") || strings.Contains(tm.Content, "?") {
				questions = append(questions, tm)
				if len(questions) >= 5 {
					break
				}
			}
		}
	}
	prof, _ := m.GetProfile("deamon-boss")
	writeJSON(w, http.StatusOK, map[string]any{
		"success":           true,
		"boss_loop_enabled": boss.BossLoopEnabled,
		"boss_status":       prof.Status,
		"live_step":         prof.LiveStep,
		"latest":            latestAsk,
		"questions":         questions,
		"thread":            msgs,
	})
}
