package history

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/woyin/skills-manager/internal/lockfile"
)

func TestLegacySnapshot(t *testing.T) {
	data := t.TempDir()
	src := filepath.Join(data, "history", "demo", "old")
	if err := os.MkdirAll(src, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	id, err := lockfile.ComputeHash(src)
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(filepath.Dir(src), id)
	if err = os.Rename(src, dest); err != nil {
		t.Fatal(err)
	}
	if got, e := Resolve(data, "demo", id); e != nil || got != dest {
		t.Fatal(got, e)
	}
	if _, err = Save(data, "demo", dest); err != nil {
		t.Fatal(err)
	}
	if versions, e := List(data, "demo"); e != nil || len(versions) != 2 {
		t.Fatal(versions, e)
	}
}

func TestSnapshotEmptyDirectories(t *testing.T) {
	data, src := t.TempDir(), t.TempDir()
	if _, err := Save(data, "demo", src); err == nil {
		t.Fatal("missing manifest")
	}
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	id, err := Save(data, "demo", src)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(src, "empty"), 0700); err != nil {
		t.Fatal(err)
	}
	next, err := Save(data, "demo", src)
	if err != nil || next == id {
		t.Fatal(next, err)
	}
	identical, err := Save(data, "demo", src)
	if err != nil || identical != next {
		t.Fatal(identical, err)
	}
	if _, err = List(data, "../demo"); err == nil {
		t.Fatal("invalid name accepted")
	}
	if err = os.Mkdir(filepath.Join(src, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = Save(data, "demo", src); err == nil {
		t.Fatal("checkout accepted")
	}
}

func TestSnapshotLink(t *testing.T) {
	data, src := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("demo"), 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(src, "alias")
	if err := os.Symlink("SKILL.md", alias); err != nil {
		t.Fatal(err)
	}
	id, err := Save(data, "demo", src)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := Resolve(data, "demo", id)
	if err != nil {
		t.Fatal(err)
	}
	if target, e := os.Readlink(filepath.Join(dir, "alias")); e != nil || target != "SKILL.md" {
		t.Fatal(target, e)
	}
	if err = os.Symlink("../outside", filepath.Join(src, "escaped")); err != nil {
		t.Fatal(err)
	}
	if _, err = Save(data, "demo", src); err == nil {
		t.Fatal("accepted external link")
	}
}

func TestSnapshotExecutableChange(t *testing.T) {
	data, src := t.TempDir(), t.TempDir()
	for _, name := range []string{"SKILL.md", "run"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a, err := Save(data, "demo", src)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(filepath.Join(src, "run"), 0700); err != nil {
		t.Fatal(err)
	}
	b, err := Save(data, "demo", src)
	if err != nil || a == b {
		t.Fatalf("executable bit did not change version: %v", err)
	}
	p, err := Resolve(data, "demo", b)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(filepath.Join(p, "run"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Resolve(data, "demo", b); err == nil {
		t.Fatal("unexpected permission change ignored")
	}
}
