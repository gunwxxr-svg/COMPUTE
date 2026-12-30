package dsh

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const managedNodeVersion = "v24.11.0"

func (m *Manager) managedNodeDir() string {
	home := m.HomeDir
	if strings.TrimSpace(home) == "" {
		home, _ = os.UserHomeDir()
	}
	return filepath.Join(home, ".demon", "tools", "node24")
}

func (m *Manager) managedNodeBin() string {
	p := filepath.Join(m.managedNodeDir(), "bin", "node")
	if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
		return p
	}
	return ""
}

func (m *Manager) managedPnpmBin() string {
	for _, name := range []string{"pnpm", "npx"} {
		p := filepath.Join(m.managedNodeDir(), "bin", name)
		if name == "pnpm" {
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				return p
			}
		}
	}
	return ""
}

func linuxNodeArch() (string, error) {
	switch runtime.GOARCH {
	case "amd64":
		return "x64", nil
	case "arm64":
		return "arm64", nil
	default:
		return "", fmt.Errorf("unsupported Linux arch %s for automatic Node.js %s download", runtime.GOARCH, managedNodeVersion)
	}
}

// ensureLinuxNode downloads official standalone Node 24 LTS into ~/.demon/tools/node24
// when host Linux /usr/bin/node is missing or older than minNodeVersion (24.9.0).
func (m *Manager) ensureLinuxNode(ctx context.Context, j *installJob) error {
	if existing := m.nodeBin(); existing != "" && versionAtLeast(m.toolVersion(existing), minNodeVersion) {
		if m.pnpmBin() != "" {
			return nil
		}
	}
	arch, err := linuxNodeArch()
	if err != nil {
		return err
	}
	destDir := m.managedNodeDir()
	if m.managedNodeBin() == "" || !versionAtLeast(m.toolVersion(m.managedNodeBin()), minNodeVersion) {
		tarName := fmt.Sprintf("node-%s-linux-%s", managedNodeVersion, arch)
		url := fmt.Sprintf("https://nodejs.org/dist/%s/%s.tar.gz", managedNodeVersion, tarName)
		j.logf("Host Node.js is older than %s: downloading %s into %s…", minNodeVersion, url, destDir)

		stage := destDir + ".stage"
		_ = os.RemoveAll(stage)
		if err := os.MkdirAll(stage, 0o755); err != nil {
			return err
		}
		defer os.RemoveAll(stage)

		dlCtx, cancel := context.WithTimeout(ctx, 4*time.Minute)
		defer cancel()
		req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		resp, err := (&http.Client{Timeout: 4 * time.Minute}).Do(req)
		if err != nil {
			return fmt.Errorf("failed downloading Node %s: %w", managedNodeVersion, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return fmt.Errorf("Node %s download returned HTTP %d", managedNodeVersion, resp.StatusCode)
		}
		if err := extractTarGzStripPrefix(resp.Body, tarName+"/", stage); err != nil {
			return fmt.Errorf("extract Node %s failed: %w", managedNodeVersion, err)
		}
		_ = os.RemoveAll(destDir)
		if err := os.MkdirAll(filepath.Dir(destDir), 0o755); err != nil {
			return err
		}
		if err := os.Rename(stage, destDir); err != nil {
			return err
		}
	}

	if m.pnpmBin() == "" {
		npmBin := filepath.Join(destDir, "bin", "npm")
		if _, err := os.Stat(npmBin); err == nil {
			j.logf("Installing pnpm under %s…", destDir)
			cmd := exec.CommandContext(ctx, npmBin, "install", "-g", "pnpm")
			cmd.Env = append(os.Environ(), "PATH="+filepath.Join(destDir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
			if err := m.runCmdLogged(j, cmd, destDir); err != nil {
				return fmt.Errorf("installing pnpm failed: %w", err)
			}
		}
	}
	return nil
}

func extractTarGzStripPrefix(r io.Reader, stripPrefix, destDir string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	cleanDest := filepath.Clean(destDir) + string(os.PathSeparator)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(hdr.Name, stripPrefix)
		rel = strings.TrimLeft(rel, "/")
		if rel == "" || rel == "." {
			continue
		}
		target := filepath.Clean(filepath.Join(destDir, rel))
		if !strings.HasPrefix(target, cleanDest) {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, os.FileMode(hdr.Mode)|0o755); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			_ = os.RemoveAll(target)
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode))
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			f.Close()
		}
	}
	return nil
}
