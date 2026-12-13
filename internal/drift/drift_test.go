package drift

import (
	"github.com/woyin/skills-manager/internal/lockfile"
	"github.com/woyin/skills-manager/internal/tool"
	"os"
	"path/filepath"
	"testing"
)

func TestInspectLock(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(t.TempDir(), "sm.db")
	dest := filepath.Join(dir, tool.Claude.ProjectSkillDir, "demo")
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	must(os.MkdirAll(dest, 0755))
	file := filepath.Join(dest, "SKILL.md")
	must(os.WriteFile(file, []byte("original"), 0644))
	h, e := lockfile.ComputeHash(dest)
	must(e)
	must(lockfile.NewManager(dir).Upsert("demo", &lockfile.SkillEntry{ComputedHash: h, Source: "origin", Ref: "v1"}))
	check := func(status string) {
		t.Helper()
		r, e := Inspect(t.Context(), dir, dir, db, t.TempDir())
		must(e)
		if len(r.Skills) != 1 || r.Skills[0].Status != status || r.Skills[0].Version != "v1" || r.HasIssues() != (status != "clean") {
			t.Fatalf("want %s: %+v", status, r)
		}
	}
	check("clean")
	must(os.WriteFile(file, []byte("changed"), 0644))
	check("modified")
	must(os.RemoveAll(dest))
	check("missing")
	must(os.Symlink(filepath.Join(dir, "absent"), dest))
	check("broken_link")
	if _, e := os.Stat(db); !os.IsNotExist(e) {
		t.Fatal("created database")
	}
}
