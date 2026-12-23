package storage

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBackupAndListFiles(t *testing.T) {
	home := t.TempDir()
	mount := t.TempDir()
	t.Setenv("DEMON_DRIVE_MOUNT", mount)

	tokPath := filepath.Join(home, ".gemini", "jetski-standalone-oauth-token")
	if err := os.MkdirAll(filepath.Dir(tokPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokPath, []byte(`{"id_token_email":"x@example.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	m := NewManager(home)
	dest, n, err := m.BackupState()
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || dest == "" {
		t.Fatalf("unexpected backup result: dest=%q n=%d", dest, n)
	}

	files, err := m.ListFiles("backups")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("expected 1 backup folder, got %d", len(files))
	}
	if _, err := m.ListFiles("../../etc"); err == nil {
		t.Fatal("expected path traversal rejection")
	}
}

func TestRcloneRemoteAndAPIMode(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home)

	t.Setenv("DEMON_RCLONE_REMOTE", "")
	root, base := m.rcloneRemote()
	if root != "gdrive:" || base != "gdrive:DEAMON" {
		t.Fatalf("unexpected default remote: root=%q base=%q", root, base)
	}

	t.Setenv("DEMON_RCLONE_REMOTE", "customdrive:Archive/2026///")
	root, base = m.rcloneRemote()
	if root != "customdrive:" || base != "customdrive:Archive/2026" {
		t.Fatalf("unexpected custom remote: root=%q base=%q", root, base)
	}

	t.Setenv("DEMON_DRIVE_MODE", "api")
	if !m.apiMode(DiskStat{Mounted: false}) {
		t.Fatal("expected apiMode true when DEMON_DRIVE_MODE=api")
	}

	t.Setenv("DEMON_DRIVE_MODE", "API")
	if !m.apiMode(DiskStat{Mounted: true}) {
		t.Fatal("expected DEMON_DRIVE_MODE=API to force apiMode true")
	}

	t.Setenv("DEMON_DRIVE_MODE", "")
	m.MountPoint = filepath.Join(home, "custom-mount")
	if m.apiMode(DiskStat{Mounted: false}) {
		t.Fatal("expected apiMode false for non-default mount point without DEMON_DRIVE_MODE=api")
	}
	if m.apiMode(DiskStat{Mounted: true}) {
		t.Fatal("expected apiMode false when FUSE drive is mounted")
	}
}

