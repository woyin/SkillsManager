package backup

import (
	"bytes"
	"database/sql"
	_ "modernc.org/sqlite"
	"os"
	"path/filepath"
	"testing"
)

func fixture(t *testing.T) *Manager {
	t.Helper()
	return New(t.TempDir(), t.TempDir(), t.TempDir())
}
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func contents(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	must(t, err)
	return b
}
func TestLiveWALSnapshot(t *testing.T) {
	m := fixture(t)
	db, err := sql.Open("sqlite", filepath.Join(m.dataDir, "sm.db"))
	must(t, err)
	defer db.Close()
	_, err = db.Exec(`PRAGMA journal_mode=WAL;CREATE TABLE marker(n INTEGER);PRAGMA wal_checkpoint(TRUNCATE);INSERT INTO marker VALUES (1)`)
	must(t, err)
	path, err := m.Backup("live")
	must(t, err)
	other := fixture(t)
	must(t, other.Restore(path))
	restored, err := sql.Open("sqlite", filepath.Join(other.dataDir, "sm.db"))
	must(t, err)
	defer restored.Close()
	var n int
	must(t, restored.QueryRow(`SELECT count(*) FROM marker`).Scan(&n))
	if n != 1 {
		t.Fatalf("snapshot contains %d records", n)
	}
	_, err = db.Exec(`INSERT INTO marker VALUES (2)`)
	must(t, err)
	must(t, m.Restore(path))
	must(t, db.QueryRow(`SELECT count(*) FROM marker`).Scan(&n))
	if n != 1 {
		t.Fatalf("live restore contains %d records", n)
	}
}
func TestFailedBackupPreservesPrevious(t *testing.T) {
	m := fixture(t)
	p, err := m.Backup("good")
	must(t, err)
	old := contents(t, p)
	m.profilesDir = filepath.Join(m.profilesDir, "missing")
	if _, err = m.Backup("good"); err == nil {
		t.Fatal("expected failure")
	}
	if !bytes.Equal(old, contents(t, p)) {
		t.Fatal("previous backup overwritten")
	}
	entries, err := os.ReadDir(m.backupsDir())
	must(t, err)
	if len(entries) != 1 {
		t.Fatal(entries)
	}
}
func TestFailedRestorePreservesFiles(t *testing.T) {
	m := fixture(t)
	a := filepath.Join(m.registryDir, "a")
	b := filepath.Join(m.profilesDir, "b")
	must(t, os.WriteFile(a, []byte("old"), 0600))
	must(t, os.WriteFile(b, []byte("old"), 0600))
	p, err := m.Backup("good")
	must(t, err)
	must(t, os.WriteFile(a, []byte("new"), 0600))
	must(t, os.Remove(b))
	must(t, os.Mkdir(b, 0700))
	if m.Restore(p) == nil {
		t.Fatal("expected conflict")
	}
	if string(contents(t, a)) != "new" {
		t.Fatal("partial restore")
	}
}
func TestCommitFailureRevertsEarlierChanges(t *testing.T) {
	m := fixture(t)
	a := filepath.Join(m.registryDir, "a")
	must(t, os.WriteFile(a, []byte("current"), 0600))
	path := filepath.Join(t.TempDir(), "broken.tar.gz")
	writeTarGzEntries(t, path, map[string]string{"registry/a": "old", "profiles/new/file": "extra", "data/sm.db": "invalid sqlite"})
	if m.Restore(path) == nil {
		t.Fatal("expected database failure")
	}
	if string(contents(t, a)) != "current" {
		t.Fatal("replacement not rolled back")
	}
	entries, err := os.ReadDir(m.profilesDir)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal(entries)
	}
}

func TestPreviewAndBackupRejectUnsafeEntries(t *testing.T) {
	m := fixture(t)
	if _, err := m.Backup("../outside"); err == nil {
		t.Fatal("accepted nonlocal name")
	}
	outside := t.TempDir()
	must(t, os.Symlink(outside, filepath.Join(m.registryDir, "link")))
	p := filepath.Join(t.TempDir(), "in.tar.gz")
	writeTarGzEntries(t, p, map[string]string{"registry/link/file": "x"})
	if _, err := m.Preview(p); err == nil {
		t.Fatal("preview accepted link parent")
	}
	if _, err := m.Backup("links"); err == nil {
		t.Fatal("backup followed link")
	}
}

func TestCorruptTrailerRejected(t *testing.T) {
	m := fixture(t)
	a := filepath.Join(m.registryDir, "a")
	must(t, os.WriteFile(a, []byte("old"), 0600))
	p, err := m.Backup("bad")
	must(t, err)
	b := contents(t, p)
	b[len(b)-1] ^= 1
	must(t, os.WriteFile(p, b, 0600))
	must(t, os.WriteFile(a, []byte("new"), 0600))
	if m.Restore(p) == nil || string(contents(t, a)) != "new" {
		t.Fatal("corrupt archive accepted")
	}
}
