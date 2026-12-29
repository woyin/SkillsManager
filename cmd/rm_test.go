package cmd

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woyin/skills-manager/internal/lockfile"
	"github.com/woyin/skills-manager/internal/tool"
)

// captureRmStderr 运行 fn 并返回其写入 stderr 的内容。
func captureRmStderr(t *testing.T, fn func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStderr := os.Stderr
	os.Stderr = writer
	fn()
	writer.Close()
	os.Stderr = oldStderr
	var buf bytes.Buffer
	io.Copy(&buf, reader)
	return buf.String()
}

// TestKnownProjectPathsWarnsOnCorruptIndex 验证锁/索引损坏时提示“引用可能
// 不完整”，而不是静默返回空列表。
func TestKnownProjectPathsWarnsOnCorruptIndex(t *testing.T) {
	oldData := DataDir
	DataDir = t.TempDir()
	t.Cleanup(func() { DataDir = oldData })
	if err := os.WriteFile(dbPath(), []byte("not a sqlite database"), 0644); err != nil {
		t.Fatal(err)
	}

	out := captureRmStderr(t, func() { knownProjectPaths() })
	if !strings.Contains(out, "reference list may be incomplete") {
		t.Fatalf("expected incomplete-reference warning, got %q", out)
	}
}

// TestKnownProjectPathsWarnsWhenIndexUnavailable 验证索引无法打开时同样提示，
// 不假称完整无引用。
func TestKnownProjectPathsWarnsWhenIndexUnavailable(t *testing.T) {
	oldData := DataDir
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0644); err != nil {
		t.Fatal(err)
	}
	DataDir = blocker
	t.Cleanup(func() { DataDir = oldData })

	out := captureRmStderr(t, func() { knownProjectPaths() })
	if !strings.Contains(out, "reference list may be incomplete") {
		t.Fatalf("expected incomplete-reference warning, got %q", out)
	}
}

// TestKnownProjectPathsSilentOnEmptyIndex 验证正常的空索引不算错误、不输出告警。
func TestKnownProjectPathsSilentOnEmptyIndex(t *testing.T) {
	oldData := DataDir
	DataDir = t.TempDir()
	t.Cleanup(func() { DataDir = oldData })

	out := captureRmStderr(t, func() { knownProjectPaths() })
	if out != "" {
		t.Fatalf("empty index must not warn, got %q", out)
	}
}

// setupRmGlobals 还原 rm 的包级 flag。
func setupRmGlobals(t *testing.T) {
	t.Helper()
	oldProject, oldDir := rmProject, rmDir
	t.Cleanup(func() { rmProject, rmDir = oldProject, oldDir })
}

// TestRmScanDirsDefaultIncludesProjectAndGlobal 默认扫全局 + 项目。
func TestRmScanDirsDefaultIncludesProjectAndGlobal(t *testing.T) {
	setupRmGlobals(t)
	rmProject = false
	rmDir = t.TempDir()
	dirs := rmScanDirs(tool.Claude)
	if len(dirs) != 2 {
		t.Fatalf("got %d dirs, want 2 (global + project)", len(dirs))
	}
}

// TestRmScanDirsProjectOnly 验证 --project 仅项目级。
func TestRmScanDirsProjectOnly(t *testing.T) {
	setupRmGlobals(t)
	projectDir := t.TempDir()
	rmProject = true
	rmDir = projectDir
	dirs := rmScanDirs(tool.Claude)
	if len(dirs) != 1 {
		t.Fatalf("got %d dirs, want 1 (project only)", len(dirs))
	}
	want := filepath.Join(projectDir, tool.Claude.ProjectSkillDir)
	if dirs[0] != want {
		t.Fatalf("project dir = %s, want %s", dirs[0], want)
	}
}

// TestRmFromAgentsCleansProjectScope 验证 rm --agent --project 清项目级 symlinks。
func TestRmFromAgentsCleansProjectScope(t *testing.T) {
	setupRmGlobals(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	projectDir := t.TempDir()

	registry := filepath.Join(t.TempDir(), "registry")
	oldRegistry := RegistryDir
	RegistryDir = registry
	t.Cleanup(func() { RegistryDir = oldRegistry })

	skill := makeRegistrySkill(t, registry, "global", "target")
	projLink := filepath.Join(projectDir, tool.Claude.ProjectSkillDir, "target")
	makeLink(t, projLink, skill)

	rmAgents = []string{"claude"}
	rmSkills = []string{"target"}
	rmProject = true
	rmDir = projectDir
	if err := removeFromAgents(nil); err != nil {
		t.Fatalf("removeFromAgents: %v", err)
	}
	assertGone(t, projLink)

	// 全局无此链接，确保不报错
	if _, err := os.Lstat(filepath.Join(home, tool.Claude.SkillDir, "target")); !os.IsNotExist(err) {
		t.Fatalf("global link unexpectedly exists")
	}
}

// TestRemoveFromProjectLock verifies that removing a skill also deletes its
// entry from the project skills-lock.json, keeping the lockfile in sync.
func TestRemoveFromProjectLock(t *testing.T) {
	setupRmGlobals(t)
	projectDir := t.TempDir()
	rmDir = projectDir

	// Seed a lockfile with two skills.
	lm := lockfile.NewManager(projectDir)
	lock := &lockfile.LocalLock{Skills: map[string]*lockfile.SkillEntry{
		"keep":  {Source: "owner/repo", SourceType: "github", ComputedHash: "h1"},
		"purge": {Source: "owner/repo", SourceType: "github", ComputedHash: "h2"},
	}}
	if err := lm.Save(lock); err != nil {
		t.Fatal(err)
	}

	removeFromProjectLock("purge")

	got, err := lm.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Skills["purge"]; ok {
		t.Error("purge should have been removed from lockfile")
	}
	if _, ok := got.Skills["keep"]; !ok {
		t.Error("keep should remain in lockfile")
	}
}

// TestRemoveFromProjectLockNoLockfile verifies no error when no lockfile exists.
func TestRemoveFromProjectLockNoLockfile(t *testing.T) {
	setupRmGlobals(t)
	rmDir = t.TempDir()
	// Should be a no-op without error.
	removeFromProjectLock("anything")
}

// TestEveSubagentSkillDirsDiscoversSubagentDirs verifies the Eve subagent
// directory discovery used by rm to clean agent/subagents/<name>/skills.
func TestEveSubagentSkillDirsDiscoversSubagentDirs(t *testing.T) {
	setupRmGlobals(t)
	projectDir := t.TempDir()
	rmDir = projectDir

	// Two subagents: one with a skills dir, one without.
	resSkills := filepath.Join(projectDir, "agent", "subagents", "researcher", "skills")
	emptySub := filepath.Join(projectDir, "agent", "subagents", "empty")
	if err := os.MkdirAll(resSkills, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(emptySub, 0755); err != nil {
		t.Fatal(err)
	}

	dirs := eveSubagentSkillDirs()
	if len(dirs) != 1 {
		t.Fatalf("got %d dirs, want 1 (only subagents with a skills dir)", len(dirs))
	}
	if dirs[0] != resSkills {
		t.Errorf("dir = %s, want %s", dirs[0], resSkills)
	}
}

// TestRemoveSkillCleansEveSubagentDir verifies that rm removes a skill
// installed into an Eve subagent directory (agent/subagents/<name>/skills),
// which is outside the per-tool skill-dir scan. Mirrors npx skills remove,
// which scans getEveSubagentSkillsDir for each subagent.
func TestRemoveSkillCleansEveSubagentDir(t *testing.T) {
	tmpHome := t.TempDir()
	setTestHome(t, tmpHome)
	withTestRegistry(t)

	setupRmGlobals(t)
	projectDir := t.TempDir()
	rmDir = projectDir

	// Place a skill directly in an Eve subagent skills dir (no registry
	// original) and ensure rm removes it.
	subSkillDir := filepath.Join(projectDir, "agent", "subagents", "researcher", "skills", "alpha")
	if err := os.MkdirAll(subSkillDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subSkillDir, "SKILL.md"), []byte("# alpha"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := removeSkill("alpha", []string{"alpha"}); err != nil {
		t.Fatalf("removeSkill: %v", err)
	}
	if _, err := os.Lstat(subSkillDir); !os.IsNotExist(err) {
		t.Fatalf("eve subagent skill dir still exists after rm: %v", err)
	}
}

func TestRemoveMCPAndAllRegistrySkills(t *testing.T) {
	setupRmGlobals(t)
	tmpHome := t.TempDir()
	setTestHome(t, tmpHome)
	registryDir := t.TempDir()
	oldRegistry, oldYes := RegistryDir, rmYes
	RegistryDir, rmYes = registryDir, true
	t.Cleanup(func() { RegistryDir, rmYes = oldRegistry, oldYes })

	if err := os.MkdirAll(filepath.Join(registryDir, "mcp"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registryDir, "mcp", "demo.json"), []byte(`{"mcpServers":{}}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := removeMCP("demo"); err != nil {
		t.Fatalf("removeMCP: %v", err)
	}
	if _, err := os.Stat(filepath.Join(registryDir, "mcp", "demo.json")); !os.IsNotExist(err) {
		t.Fatalf("MCP file should be removed: %v", err)
	}

	for _, name := range []string{"first", "second"} {
		dir := filepath.Join(registryDir, "skills", "global", name)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# "+name), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeAll(); err != nil {
		t.Fatalf("removeAll: %v", err)
	}
	for _, name := range []string{"first", "second"} {
		if _, err := os.Stat(filepath.Join(registryDir, "skills", "global", name)); !os.IsNotExist(err) {
			t.Fatalf("skill %s should be removed: %v", name, err)
		}
	}
}

func TestCountReferencesToSeesGlobalAndProjectInstall(t *testing.T) {
	setupRmGlobals(t)
	tmpHome := t.TempDir()
	setTestHome(t, tmpHome)
	projectDir := t.TempDir()
	rmDir = projectDir
	source := filepath.Join(t.TempDir(), "source")
	if err := os.MkdirAll(source, 0755); err != nil {
		t.Fatal(err)
	}
	for _, link := range []string{
		filepath.Join(tmpHome, tool.Claude.SkillDir, "linked"),
		filepath.Join(projectDir, tool.Claude.ProjectSkillDir, "linked"),
	} {
		if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(source, link); err != nil {
			t.Fatal(err)
		}
	}
	if got := countReferencesTo(source, "linked"); got < 2 {
		t.Fatalf("countReferencesTo = %d, want at least 2", got)
	}
}

func TestRemoveSkillLegacyRemovesInstallsAndRegistryOriginal(t *testing.T) {
	setupRmGlobals(t)
	tmpHome := t.TempDir()
	setTestHome(t, tmpHome)
	registryDir := t.TempDir()
	oldRegistry := RegistryDir
	RegistryDir = registryDir
	t.Cleanup(func() { RegistryDir = oldRegistry })
	projectDir := t.TempDir()
	rmDir, rmProject = projectDir, false

	source := makeRegistrySkill(t, registryDir, "global", "legacy")
	for _, link := range []string{
		filepath.Join(tmpHome, tool.Claude.SkillDir, "legacy"),
		filepath.Join(projectDir, tool.Claude.ProjectSkillDir, "legacy"),
	} {
		if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(source, link); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeSkillLegacy("legacy", []string{"legacy", "global"}); err != nil {
		t.Fatalf("removeSkillLegacy: %v", err)
	}
	if _, err := os.Stat(source); !os.IsNotExist(err) {
		t.Fatalf("registry original should be removed: %v", err)
	}
}

// seedRmRegistrySkill 在 registryDir/skills/global/name 下创建一个最小技能。
func seedRmRegistrySkill(t *testing.T, registryDir, name string) string {
	t.Helper()
	dir := filepath.Join(registryDir, "skills", "global", name)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# "+name), 0644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestRemoveAllBatchesLockfileAndIndex 验证 sm rm --all 批量清理：
// 一次性删除所有链接与同名安装，并在循环外一次写回 skills-lock.json。
func TestRemoveAllBatchesLockfileAndIndex(t *testing.T) {
	setupRmGlobals(t)
	tmpHome := t.TempDir()
	setTestHome(t, tmpHome)
	registryDir := t.TempDir()
	oldRegistry, oldYes := RegistryDir, rmYes
	RegistryDir, rmYes = registryDir, true
	t.Cleanup(func() { RegistryDir, rmYes = oldRegistry, oldYes })

	projectDir := t.TempDir()
	rmProject, rmDir = false, projectDir

	names := []string{"alpha", "beta", "gamma"}
	seed := map[string]*lockfile.SkillEntry{
		"keep": {Source: "o/r", SourceType: "github", ComputedHash: "h"},
	}
	for _, name := range names {
		original := seedRmRegistrySkill(t, registryDir, name)
		seed[name] = &lockfile.SkillEntry{Source: "o/r", SourceType: "github", ComputedHash: "h"}
		for _, link := range []string{
			filepath.Join(projectDir, tool.Claude.ProjectSkillDir, name),
			filepath.Join(tmpHome, tool.Codex.SkillDir, name),
		} {
			if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(original, link); err != nil {
				t.Fatal(err)
			}
		}
	}
	lm := lockfile.NewManager(projectDir)
	if err := lm.Save(&lockfile.LocalLock{Version: 1, Skills: seed}); err != nil {
		t.Fatal(err)
	}

	if err := removeAll(); err != nil {
		t.Fatalf("removeAll: %v", err)
	}
	for _, name := range names {
		if _, err := os.Stat(filepath.Join(registryDir, "skills", "global", name)); !os.IsNotExist(err) {
			t.Errorf("registry skill %s should be removed: %v", name, err)
		}
		for _, link := range []string{
			filepath.Join(projectDir, tool.Claude.ProjectSkillDir, name),
			filepath.Join(tmpHome, tool.Codex.SkillDir, name),
		} {
			if _, err := os.Lstat(link); !os.IsNotExist(err) {
				t.Errorf("install link %s should be removed: %v", link, err)
			}
		}
	}
	got, err := lm.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Skills["keep"]; !ok {
		t.Error("unrelated lock entry keep should remain")
	}
	for _, name := range names {
		if _, ok := got.Skills[name]; ok {
			t.Errorf("lock entry %s should be removed", name)
		}
	}
}

// TestRemoveAllWarnsOnceOnCorruptLockfile 验证批量写回只尝试一次：锁文件损坏时
// 整个 --all 只产生一条告警，而不是每个技能各一条（旧 O(S²) 行为）。
func TestRemoveAllWarnsOnceOnCorruptLockfile(t *testing.T) {
	setupRmGlobals(t)
	setTestHome(t, t.TempDir())
	registryDir := t.TempDir()
	oldRegistry, oldYes := RegistryDir, rmYes
	RegistryDir, rmYes = registryDir, true
	t.Cleanup(func() { RegistryDir, rmYes = oldRegistry, oldYes })

	projectDir := t.TempDir()
	rmProject, rmDir = false, projectDir
	for _, name := range []string{"one", "two", "three"} {
		seedRmRegistrySkill(t, registryDir, name)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "skills-lock.json"), []byte("not json"), 0644); err != nil {
		t.Fatal(err)
	}

	var rmErr error
	out := captureRmStderr(t, func() { rmErr = removeAll() })
	if rmErr != nil {
		t.Fatalf("removeAll: %v", rmErr)
	}
	if got := strings.Count(out, "warning: removing"); got != 1 {
		t.Fatalf("lockfile warnings = %d, want 1; stderr=%q", got, out)
	}
}

// BenchmarkRemoveAll measures sm rm --all over 50 skills × 4 install links.
func BenchmarkRemoveAll(b *testing.B) {
	oldRegistry, oldYes := RegistryDir, rmYes
	oldProject, oldDir := rmProject, rmDir
	b.Cleanup(func() {
		RegistryDir, rmYes = oldRegistry, oldYes
		rmProject, rmDir = oldProject, oldDir
	})
	rmYes, rmProject = true, false

	const skillCount = 50
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		home := b.TempDir()
		projectDir := b.TempDir()
		registryDir := b.TempDir()
		b.Setenv("HOME", home)
		RegistryDir, rmDir = registryDir, projectDir

		entries := make(map[string]*lockfile.SkillEntry, skillCount)
		for s := 0; s < skillCount; s++ {
			name := fmt.Sprintf("skill-%02d", s)
			original := filepath.Join(registryDir, "skills", "global", name)
			if err := os.MkdirAll(original, 0755); err != nil {
				b.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(original, "SKILL.md"), []byte("# "+name), 0644); err != nil {
				b.Fatal(err)
			}
			entries[name] = &lockfile.SkillEntry{Source: "o/r", SourceType: "github", ComputedHash: "h"}
			for _, link := range []string{
				filepath.Join(projectDir, tool.Claude.ProjectSkillDir, name),
				filepath.Join(projectDir, tool.Codex.ProjectSkillDir, name),
				filepath.Join(home, tool.Claude.SkillDir, name),
				filepath.Join(home, tool.Codex.SkillDir, name),
			} {
				if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
					b.Fatal(err)
				}
				if err := os.Symlink(original, link); err != nil {
					b.Fatal(err)
				}
			}
		}
		lm := lockfile.NewManager(projectDir)
		if err := lm.Save(&lockfile.LocalLock{Version: 1, Skills: entries}); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if err := removeAll(); err != nil {
			b.Fatal(err)
		}
	}
}
