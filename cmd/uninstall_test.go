package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woyin/skills-manager/internal/lockfile"
	"github.com/woyin/skills-manager/internal/tool"
)

func TestUninstallCanRemoveOneSkillFromOneGlobalAgent(t *testing.T) {
	home := t.TempDir()
	registry := filepath.Join(t.TempDir(), "registry")
	oldRegistry := RegistryDir
	RegistryDir = registry
	t.Cleanup(func() { RegistryDir = oldRegistry })

	codexSkill := makeRegistrySkill(t, registry, "global", "safe")
	claudeSkill := makeRegistrySkill(t, registry, "global", "safe")
	otherSkill := makeRegistrySkill(t, registry, "global", "other")
	makeLink(t, filepath.Join(home, tool.Codex.SkillDir, "safe"), codexSkill)
	makeLink(t, filepath.Join(home, tool.Claude.SkillDir, "safe"), claudeSkill)
	makeLink(t, filepath.Join(home, tool.Codex.SkillDir, "other"), otherSkill)

	removed, err := removeInstalledSymlinks(uninstallOptions{homeDir: home, agents: []string{"codex"}, skills: []string{"safe"}})
	if err != nil {
		t.Fatalf("removeInstalledSymlinks failed: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed %d links, want 1", removed)
	}
	assertGone(t, filepath.Join(home, tool.Codex.SkillDir, "safe"))
	assertExists(t, filepath.Join(home, tool.Claude.SkillDir, "safe"))
	assertExists(t, filepath.Join(home, tool.Codex.SkillDir, "other"))
}

func TestUninstallCanRemoveOnlyCurrentProjectLinks(t *testing.T) {
	home := t.TempDir()
	projectDir := t.TempDir()
	registry := filepath.Join(t.TempDir(), "registry")
	oldRegistry := RegistryDir
	RegistryDir = registry
	t.Cleanup(func() { RegistryDir = oldRegistry })

	skill := makeRegistrySkill(t, registry, "global", "safe")
	globalLink := filepath.Join(home, tool.Codex.SkillDir, "safe")
	projectLink := filepath.Join(projectDir, tool.Codex.ProjectSkillDir, "safe")
	makeLink(t, globalLink, skill)
	makeLink(t, projectLink, skill)

	removed, err := removeInstalledSymlinks(uninstallOptions{homeDir: home, projectDir: projectDir, projectOnly: true})
	if err != nil {
		t.Fatalf("removeInstalledSymlinks failed: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed %d links, want 1", removed)
	}
	assertExists(t, globalLink)
	assertGone(t, projectLink)
}

func makeRegistrySkill(t *testing.T, registry, category, name string) string {
	t.Helper()
	path := filepath.Join(registry, "skills", category, name)
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatalf("creating registry skill: %v", err)
	}
	return path
}

func makeLink(t *testing.T, link, target string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
		t.Fatalf("creating link parent: %v", err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("creating symlink: %v", err)
	}
}

func assertExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("%s should exist: %v", path, err)
	}
}

func assertGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("%s should be gone, stat err %v", path, err)
	}
}

func TestUninstallSkipsAgentsWithoutGlobalSkillDir(t *testing.T) {
	home := t.TempDir()
	registry := filepath.Join(t.TempDir(), "registry")
	oldRegistry := RegistryDir
	RegistryDir = registry
	t.Cleanup(func() { RegistryDir = oldRegistry })

	skill := makeRegistrySkill(t, registry, "global", "danger")
	homeRootLink := filepath.Join(home, "danger")
	makeLink(t, homeRootLink, skill)

	removed, err := removeInstalledSymlinks(uninstallOptions{homeDir: home, agents: []string{"promptscript"}})
	if err != nil {
		t.Fatalf("removeInstalledSymlinks failed: %v", err)
	}
	if removed != 0 {
		t.Fatalf("removed %d links, want 0", removed)
	}
	assertExists(t, homeRootLink)
}

func TestUninstallDefaultRemovesProjectAndGlobal(t *testing.T) {
	home := t.TempDir()
	projectDir := t.TempDir()
	registry := filepath.Join(t.TempDir(), "registry")
	oldRegistry := RegistryDir
	RegistryDir = registry
	t.Cleanup(func() { RegistryDir = oldRegistry })

	skill := makeRegistrySkill(t, registry, "global", "safe")
	globalLink := filepath.Join(home, tool.Codex.SkillDir, "safe")
	projectLink := filepath.Join(projectDir, tool.Codex.ProjectSkillDir, "safe")
	makeLink(t, globalLink, skill)
	makeLink(t, projectLink, skill)

	removed, err := removeInstalledSymlinks(uninstallOptions{homeDir: home, projectDir: projectDir, agents: []string{"codex"}, skills: []string{"safe"}})
	if err != nil {
		t.Fatalf("removeInstalledSymlinks: %v", err)
	}
	if removed != 2 {
		t.Fatalf("removed %d, want 2 (project+global)", removed)
	}
	assertGone(t, globalLink)
	assertGone(t, projectLink)
}

// TestUninstallBatchesLockfileCleanup 验证 uninstall 批量清理项目链接后，
// 所有名字在循环外一次写回 skills-lock.json，且无关条目保留。
func TestUninstallBatchesLockfileCleanup(t *testing.T) {
	home := t.TempDir()
	projectDir := t.TempDir()
	registry := filepath.Join(t.TempDir(), "registry")
	oldRegistry := RegistryDir
	RegistryDir = registry
	t.Cleanup(func() { RegistryDir = oldRegistry })

	seed := map[string]*lockfile.SkillEntry{
		"keep": {Source: "o/r", SourceType: "github", ComputedHash: "h"},
	}
	names := []string{"alpha", "beta", "gamma"}
	for _, name := range names {
		original := makeRegistrySkill(t, registry, "global", name)
		makeLink(t, filepath.Join(projectDir, tool.Codex.ProjectSkillDir, name), original)
		seed[name] = &lockfile.SkillEntry{Source: "o/r", SourceType: "github", ComputedHash: "h"}
	}
	lm := lockfile.NewManager(projectDir)
	if err := lm.Save(&lockfile.LocalLock{Version: 1, Skills: seed}); err != nil {
		t.Fatal(err)
	}

	removed, err := removeInstalledSymlinks(uninstallOptions{
		homeDir: home, projectDir: projectDir, agents: []string{"codex"}, projectOnly: true,
	})
	if err != nil {
		t.Fatalf("removeInstalledSymlinks: %v", err)
	}
	if removed != len(names) {
		t.Fatalf("removed %d, want %d", removed, len(names))
	}
	got, err := lm.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Skills["keep"]; !ok {
		t.Error("keep should remain in lockfile")
	}
	for _, name := range names {
		if _, ok := got.Skills[name]; ok {
			t.Errorf("%s should have been removed from lockfile", name)
		}
		assertGone(t, filepath.Join(projectDir, tool.Codex.ProjectSkillDir, name))
	}
}

// TestUninstallWarnsOnceOnCorruptLockfile 验证批量写回只尝试一次：锁文件损坏时
// 只产生一条告警，而不是每个被删除的链接各一条。
func TestUninstallWarnsOnceOnCorruptLockfile(t *testing.T) {
	home := t.TempDir()
	projectDir := t.TempDir()
	registry := filepath.Join(t.TempDir(), "registry")
	oldRegistry := RegistryDir
	RegistryDir = registry
	t.Cleanup(func() { RegistryDir = oldRegistry })

	for _, name := range []string{"alpha", "beta", "gamma"} {
		original := makeRegistrySkill(t, registry, "global", name)
		makeLink(t, filepath.Join(projectDir, tool.Codex.ProjectSkillDir, name), original)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "skills-lock.json"), []byte("not json"), 0644); err != nil {
		t.Fatal(err)
	}

	var uerr error
	out := captureRmStderr(t, func() {
		_, uerr = removeInstalledSymlinks(uninstallOptions{
			homeDir: home, projectDir: projectDir, agents: []string{"codex"}, projectOnly: true,
		})
	})
	if uerr != nil {
		t.Fatalf("removeInstalledSymlinks: %v", uerr)
	}
	if got := strings.Count(out, "warning: removing"); got != 1 {
		t.Fatalf("lockfile warnings = %d, want 1; stderr=%q", got, out)
	}
}

// BenchmarkRemoveInstalledSymlinks measures uninstall over 50 project links.
func BenchmarkRemoveInstalledSymlinks(b *testing.B) {
	oldRegistry := RegistryDir
	b.Cleanup(func() { RegistryDir = oldRegistry })
	const skillCount = 50
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		home := b.TempDir()
		projectDir := b.TempDir()
		registry := filepath.Join(b.TempDir(), "registry")
		RegistryDir = registry
		entries := make(map[string]*lockfile.SkillEntry, skillCount)
		for s := 0; s < skillCount; s++ {
			name := fmt.Sprintf("skill-%02d", s)
			original := filepath.Join(registry, "skills", "global", name)
			if err := os.MkdirAll(original, 0755); err != nil {
				b.Fatal(err)
			}
			link := filepath.Join(projectDir, tool.Codex.ProjectSkillDir, name)
			if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
				b.Fatal(err)
			}
			if err := os.Symlink(original, link); err != nil {
				b.Fatal(err)
			}
			entries[name] = &lockfile.SkillEntry{Source: "o/r", SourceType: "github", ComputedHash: "h"}
		}
		lm := lockfile.NewManager(projectDir)
		if err := lm.Save(&lockfile.LocalLock{Version: 1, Skills: entries}); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if _, err := removeInstalledSymlinks(uninstallOptions{
			homeDir: home, projectDir: projectDir, agents: []string{"codex"}, projectOnly: true,
		}); err != nil {
			b.Fatal(err)
		}
	}
}
