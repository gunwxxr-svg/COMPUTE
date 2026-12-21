// Package compute offloads heavy builds, automation, and batch jobs from the 1GB Oracle VMs
// onto GitHub Actions workflows across DEAMON's 20 repositories and 2 GitHub accounts.
package compute

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"demon-agent/pkg/repos"
)

// Manager serves /api/demon/compute/ routes.
type Manager struct {
	Repos      *repos.Manager
	DriveMount string
	HomeDir    string
	APIBase    string
	Client     *http.Client
}

// NewManager creates a GitHub Actions compute dispatcher.
func NewManager(homeDir string, repoMgr *repos.Manager) *Manager {
	mnt := strings.TrimSpace(os.Getenv("DEMON_DRIVE_MOUNT"))
	if mnt == "" {
		mnt = "/mnt/demon-drive"
	}
	return &Manager{
		Repos:      repoMgr,
		DriveMount: mnt,
		HomeDir:    homeDir,
		APIBase:    "https://api.github.com",
		Client:     &http.Client{Timeout: 30 * time.Second},
	}
}

func (m *Manager) resolveRepo(query string) (repos.RepoEntry, string, error) {
	q := strings.TrimSpace(query)
	if q == "" || strings.EqualFold(q, "auto") {
		list, err := m.Repos.Load()
		if err != nil {
			return repos.RepoEntry{}, "", err
		}
		// Prefer dedicated compute worker repos first, then fall back to repo-01.
		for pass := 0; pass < 2; pass++ {
			for _, e := range list {
				if !e.Configured || !e.ComputeEnabled {
					continue
				}
				if pass == 0 && e.Role == "self-brain" {
					continue
				}
				if tok := m.Repos.ResolveToken(e); tok != "" {
					return e, tok, nil
				}
			}
		}
		return repos.RepoEntry{}, "", fmt.Errorf("no configured compute repository with an available GitHub token")
	}
	e, err := m.Repos.Find(q)
	if err != nil {
		return repos.RepoEntry{}, "", err
	}
	if !e.Configured {
		return repos.RepoEntry{}, "", fmt.Errorf("repository %s has no real GitHub URL configured", e.ID)
	}
	tok := m.Repos.ResolveToken(e)
	if tok == "" {
		return repos.RepoEntry{}, "", fmt.Errorf("missing token (%s) for %s", e.TokenEnv, e.OwnerRepo)
	}
	return e, tok, nil
}

func (m *Manager) githubReq(ctx context.Context, method, path, token string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(raw)
	}
	base := strings.TrimRight(m.APIBase, "/")
	req, err := http.NewRequestWithContext(ctx, method, base+path, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "DEAMON-Compute-Dispatcher/1.0")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := m.Client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, data, err
}

// Dispatch triggers a GitHub Actions workflow_dispatch event.
func (m *Manager) Dispatch(ctx context.Context, repoQuery, workflow, ref string, inputs map[string]string) (map[string]any, error) {
	entry, tok, err := m.resolveRepo(repoQuery)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(workflow) == "" {
		workflow = entry.Workflow
	}
	if strings.TrimSpace(ref) == "" {
		ref = entry.Branch
	}
	payload := map[string]any{
		"ref": ref,
	}
	if len(inputs) > 0 {
		payload["inputs"] = inputs
	}
	path := fmt.Sprintf("/repos/%s/actions/workflows/%s/dispatches", entry.OwnerRepo, workflow)
	code, body, err := m.githubReq(ctx, http.MethodPost, path, tok, payload)
	if err != nil {
		return nil, err
	}
	if code != http.StatusNoContent && code != http.StatusOK && code != http.StatusCreated {
		return nil, fmt.Errorf("github dispatch HTTP %d: %s", code, strings.TrimSpace(string(body)))
	}
	return map[string]any{
		"success":    true,
		"repo_id":    entry.ID,
		"owner_repo": entry.OwnerRepo,
		"account":    entry.Account,
		"workflow":   workflow,
		"ref":        ref,
	}, nil
}

// ListRuns fetches the latest workflow runs for one repo (or all configured repos if repoQuery == "").
func (m *Manager) ListRuns(ctx context.Context, repoQuery string) ([]map[string]any, error) {
	var targets []repos.RepoEntry
	if strings.TrimSpace(repoQuery) != "" {
		e, _, err := m.resolveRepo(repoQuery)
		if err != nil {
			return nil, err
		}
		targets = append(targets, e)
	} else {
		all, err := m.Repos.Load()
		if err != nil {
			return nil, err
		}
		for _, e := range all {
			if e.Configured && m.Repos.ResolveToken(e) != "" {
				targets = append(targets, e)
			}
		}
	}

	var runs []map[string]any
	for _, e := range targets {
		tok := m.Repos.ResolveToken(e)
		path := fmt.Sprintf("/repos/%s/actions/runs?per_page=5", e.OwnerRepo)
		code, data, err := m.githubReq(ctx, http.MethodGet, path, tok, nil)
		if err != nil || code >= 400 {
			continue
		}
		var resp struct {
			WorkflowRuns []struct {
				ID         int64  `json:"id"`
				Name       string `json:"name"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
				HTMLURL    string `json:"html_url"`
				HeadBranch string `json:"head_branch"`
				CreatedAt  string `json:"created_at"`
			} `json:"workflow_runs"`
		}
		if json.Unmarshal(data, &resp) != nil {
			continue
		}
		for _, r := range resp.WorkflowRuns {
			runs = append(runs, map[string]any{
				"repo_id":     e.ID,
				"owner_repo":  e.OwnerRepo,
				"account":     e.Account,
				"run_id":      r.ID,
				"name":        r.Name,
				"status":      r.Status,
				"conclusion":  r.Conclusion,
				"branch":      r.HeadBranch,
				"url":         r.HTMLURL,
				"created_at":  r.CreatedAt,
			})
		}
	}
	return runs, nil
}

// CollectArtifacts downloads artifacts from a workflow run directly into 5TB Drive (or ~/artifacts).
func (m *Manager) CollectArtifacts(ctx context.Context, repoQuery string, runID int64) (map[string]any, error) {
	entry, tok, err := m.resolveRepo(repoQuery)
	if err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/repos/%s/actions/runs/%d/artifacts", entry.OwnerRepo, runID)
	code, data, err := m.githubReq(ctx, http.MethodGet, path, tok, nil)
	if err != nil {
		return nil, err
	}
	if code >= 400 {
		return nil, fmt.Errorf("github artifacts HTTP %d: %s", code, strings.TrimSpace(string(data)))
	}
	var resp struct {
		Artifacts []struct {
			ID          int64  `json:"id"`
			Name        string `json:"name"`
			ArchiveURL  string `json:"archive_download_url"`
			SizeInBytes int64  `json:"size_in_bytes"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}

	destDir := filepath.Join(m.DriveMount, "artifacts", fmt.Sprintf("%s-run-%d", entry.Name, runID))
	if st, err := os.Stat(m.DriveMount); err != nil || !st.IsDir() {
		destDir = filepath.Join(m.HomeDir, ".demon", "artifacts", fmt.Sprintf("%s-run-%d", entry.Name, runID))
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return nil, err
	}

	var saved []string
	for _, a := range resp.Artifacts {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.ArchiveURL, nil)
		if err != nil {
			continue
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "DEAMON-Compute-Dispatcher/1.0")
		dlResp, err := m.Client.Do(req)
		if err != nil {
			continue
		}
		outPath := filepath.Join(destDir, filepath.Base(a.Name)+".zip")
		f, err := os.Create(outPath)
		if err == nil {
			_, _ = io.Copy(f, io.LimitReader(dlResp.Body, 512<<20))
			_ = f.Close()
			saved = append(saved, outPath)
		}
		_ = dlResp.Body.Close()
	}
	return map[string]any{"success": true, "directory": destDir, "files": saved}, nil
}

// ServeHTTP handles /api/demon/compute/ routes.
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/demon/compute"), "/")
	switch {
	case rest == "runs" && r.Method == http.MethodGet:
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		runs, err := m.ListRuns(ctx, r.URL.Query().Get("repo"))
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "runs": runs})

	case rest == "dispatch" && r.Method == http.MethodPost:
		var req struct {
			Repo     string            `json:"repo"`
			Workflow string            `json:"workflow"`
			Ref      string            `json:"ref"`
			Task     string            `json:"task"`
			Command  string            `json:"command"`
			Inputs   map[string]string `json:"inputs"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
			return
		}
		inputs := map[string]string{}
		for k, v := range req.Inputs {
			inputs[k] = v
		}
		if req.Task != "" {
			inputs["task"] = req.Task
		}
		if req.Command != "" {
			inputs["command"] = req.Command
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		out, err := m.Dispatch(ctx, req.Repo, req.Workflow, req.Ref, inputs)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, out)

	case rest == "collect" && r.Method == http.MethodPost:
		var req struct {
			Repo  string `json:"repo"`
			RunID int64  `json:"run_id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil || req.RunID <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "repo and positive run_id required"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		out, err := m.CollectArtifacts(ctx, req.Repo, req.RunID)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, out)

	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "unknown compute endpoint"})
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
