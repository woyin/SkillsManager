package backup

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestDamagedDatabaseRecovery(t *testing.T) {
	m := fixture(t)
	path := filepath.Join(m.dataDir, "sm.db")
	db, err := sql.Open("sqlite", path)
	must(t, err)
	_, err = db.Exec("CREATE TABLE marker(n INTEGER); INSERT INTO marker VALUES (7)")
	must(t, err)
	must(t, db.Close())
	archive, err := m.Backup("healthy")
	must(t, err)
	must(t, os.WriteFile(path, []byte("damaged database"), 0600))
	if _, err := m.Backup("bad"); err == nil {
		t.Fatal("damaged database accepted")
	}
	must(t, os.WriteFile(path+"-wal", []byte("pending"), 0600))
	if err = m.Restore(archive); err == nil {
		t.Fatal("accepted nonempty WAL")
	}
	if string(contents(t, path)) != "damaged database" {
		t.Fatal("original changed")
	}
	must(t, os.WriteFile(path+"-wal", nil, 0600))
	must(t, os.WriteFile(path+"-shm", []byte("index"), 0600))
	block := filepath.Join(m.registryDir, "unsupported")
	must(t, os.Symlink("missing", block))
	if err = m.Restore(archive); err == nil {
		t.Fatal("expected configuration backup failure")
	}
	if string(contents(t, path)) != "damaged database" || string(contents(t, path+"-shm")) != "index" {
		t.Fatal("failed isolation lost original files")
	}
	must(t, os.Remove(block))
	must(t, m.Restore(archive))
	db, err = sql.Open("sqlite", path)
	must(t, err)
	defer db.Close()
	var n int
	must(t, db.QueryRow("SELECT n FROM marker").Scan(&n))
	if n != 7 {
		t.Fatal(n)
	}
	saved, err := filepath.Glob(filepath.Join(m.dataDir, "corrupt-*", "sm.db"))
	must(t, err)
	if len(saved) != 1 || string(contents(t, saved[0])) != "damaged database" {
		t.Fatal("original database not preserved", saved)
	}
	if string(contents(t, saved[0]+"-shm")) != "index" {
		t.Fatal("shared memory file not preserved")
	}
}

func TestRestoreIntoMissingRoots(t *testing.T) {
	m := fixture(t)
	path := filepath.Join(t.TempDir(), "restore.tar.gz")
	writeTarGzEntries(t, path, map[string]string{"registry/a": "first", "profiles/b": "second"})
	must(t, os.Remove(m.registryDir))
	must(t, os.Remove(m.profilesDir))
	if _, err := m.Preview(path); err != nil {
		t.Fatal(err)
	}
	must(t, m.Restore(path))
	if string(contents(t, filepath.Join(m.registryDir, "a"))) != "first" || string(contents(t, filepath.Join(m.profilesDir, "b"))) != "second" {
		t.Fatal("missing restored files")
	}
}
func TestPreviewConflictingPaths(t *testing.T) {
	m := fixture(t)
	p := filepath.Join(t.TempDir(), "bad.tar.gz")
	writeTarGzEntries(t, p, map[string]string{"registry/a": "file", "registry/a/b": "nested"})
	if _, err := m.Preview(p); err == nil {
		t.Error("impossible target layout accepted")
	}
	if err := m.Restore(p); err == nil {
		t.Fatal("restore accepted conflicting entries")
	}
	if entries, err := m.List(); err != nil || len(entries) != 0 {
		t.Fatal("invalid archive created a pre-restore backup", entries, err)
	}
}
