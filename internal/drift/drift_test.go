package drift

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/woyin/skills-manager/internal/lockfile"
	"github.com/woyin/skills-manager/internal/registry"
	"github.com/woyin/skills-manager/internal/tool"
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

func TestInspectDeduplicatesHashesAcrossSymlinks(t *testing.T) {
	regDir := t.TempDir()
	regSkill := filepath.Join(regDir, "skills", "global", "demo")
	if err := os.MkdirAll(regSkill, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(regSkill, "SKILL.md"), []byte("# demo"), 0644); err != nil {
		t.Fatal(err)
	}

	projectDir := t.TempDir()
	agents := []tool.Tool{tool.Claude, tool.Codex, tool.Hermes}
	for _, agent := range agents {
		dest := filepath.Join(projectDir, agent.ProjectSkillDir, "demo")
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(regSkill, dest); err != nil {
			t.Fatal(err)
		}
	}

	// Multiple agent symlinks to the same registry original must collapse onto
	// a single canonical-key hash computation.
	cache := newHashCache()
	var calls atomic.Int64
	cache.compute = func(dir string) (string, string, error) {
		calls.Add(1)
		return hashDirectoryDual(dir)
	}
	for _, agent := range agents {
		dest := filepath.Join(projectDir, agent.ProjectSkillDir, "demo")
		if _, _, err := cache.hashDual(dest); err != nil {
			t.Fatalf("hash %s: %v", dest, err)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("hash computations = %d, want 1", got)
	}

	// Track the skill via the lockfile so Inspect inspects every agent symlink.
	registryHash, err := lockfile.ComputeHash(regSkill)
	if err != nil {
		t.Fatal(err)
	}
	if err := lockfile.NewManager(projectDir).Upsert("demo", &lockfile.SkillEntry{ComputedHash: registryHash, Source: "origin", Ref: "v1"}); err != nil {
		t.Fatal(err)
	}

	report, err := Inspect(t.Context(), projectDir, projectDir, filepath.Join(t.TempDir(), "sm.db"), regDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Skills) != len(agents) {
		t.Fatalf("skills = %d, want %d: %+v", len(report.Skills), len(agents), report)
	}
	for _, skill := range report.Skills {
		if skill.Status != "clean" || skill.ExpectedHash == "" || skill.ActualHash != skill.ExpectedHash {
			t.Fatalf("skill not clean: %+v", skill)
		}
	}
}

func TestInspectReusesExpectedHashForSameRealDir(t *testing.T) {
	regDir := t.TempDir()
	regSkill := filepath.Join(regDir, "skills", "global", "demo")
	if err := os.MkdirAll(regSkill, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(regSkill, "SKILL.md"), []byte("# demo"), 0644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "demo")
	if err := os.Symlink(regSkill, link); err != nil {
		t.Fatal(err)
	}

	reg := registry.New(regDir)
	cache := newHashCache()
	var calls atomic.Int64
	cache.compute = func(dir string) (string, string, error) {
		calls.Add(1)
		return hashDirectoryDual(dir)
	}

	expected := expectedSkill(reg, "demo", nil, cache)
	if expected.ExpectedHash == "" {
		t.Fatalf("expected hash empty: %+v", expected)
	}
	inspected := expected
	inspected.Path = link
	inspectSkill(&inspected, reg, cache)
	if inspected.Status != "clean" {
		t.Fatalf("status = %s: %+v", inspected.Status, inspected)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("hash computations = %d, want 1", got)
	}
}

func BenchmarkDriftInspect(b *testing.B) {
	regDir := b.TempDir()
	regSkill := filepath.Join(regDir, "skills", "global", "demo")
	if err := os.MkdirAll(regSkill, 0755); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(regSkill, "SKILL.md"), []byte("# demo"), 0644); err != nil {
		b.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		name := filepath.Join(regSkill, fmt.Sprintf("file-%02d.txt", i))
		if err := os.WriteFile(name, []byte("payload"), 0644); err != nil {
			b.Fatal(err)
		}
	}
	projectDir := b.TempDir()
	for _, agent := range []tool.Tool{tool.Claude, tool.Codex, tool.Hermes} {
		dest := filepath.Join(projectDir, agent.ProjectSkillDir, "demo")
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			b.Fatal(err)
		}
		if err := os.Symlink(regSkill, dest); err != nil {
			b.Fatal(err)
		}
	}
	db := filepath.Join(b.TempDir(), "sm.db")
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Inspect(ctx, projectDir, projectDir, db, regDir); err != nil {
			b.Fatal(err)
		}
	}
}

