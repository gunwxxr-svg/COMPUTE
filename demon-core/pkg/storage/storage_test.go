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
