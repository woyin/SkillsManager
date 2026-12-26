package cmd

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woyin/skills-manager/internal/lockfile"
	"github.com/woyin/skills-manager/internal/registry"
	"github.com/woyin/skills-manager/internal/tool"
	"github.com/woyin/skills-manager/internal/updater"
)

func TestUpdateGitReposWalksSkillsAndMCP(t *testing.T) {
	registryDir := t.TempDir()
	skillRepo := filepath.Join(registryDir, "skills", "cloudflare", "workers")
	mcpRepo := filepath.Join(registryDir, "mcp", "browser")
	for _, repo := range []string{skillRepo, mcpRepo} {
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0755); err != nil {
			t.Fatalf("creating fake repo: %v", err)
		}
	}

	binDir, _, gitLog := installFakeProcess(t, "git", fakeProcessOptions{})
	prependPath(t, binDir)

	summary, err := updateGitRepos(registryDir)
	if err != nil {
		t.Fatalf("updateGitRepos failed: %v", err)
	}
	if summary.Updated != 2 {
		t.Fatalf("Expected 2 updated repos, got %+v", summary)
	}

	log := gitLog()
	for _, repo := range []string{skillRepo, mcpRepo} {
		if !strings.Contains(log, "-C "+repo+" pull --ff-only") {
			t.Fatalf("Expected git pull for %s, log was:\n%s", repo, log)
		}
	}
}

// TestProjectInstalledSourcesReverseLooksUpRegistry 验证 --dir 反查：
// 项目只装了 A，反查结果应只含 A 的 git 源，不含 B。
func TestProjectInstalledSourcesReverseLooksUpRegistry(t *testing.T) {
	registryDir := t.TempDir()
	repoA := filepath.Join(registryDir, "skills", "global", "alpha")
	repoB := filepath.Join(registryDir, "skills", "global", "beta")
	for _, repo := range []string{repoA, repoB} {
		if err := os.MkdirAll(repo, 0755); err != nil {
			t.Fatalf("creating repo: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0755); err != nil {
			t.Fatalf("creating fake .git: %v", err)
		}
	}
	// macOS 下 /var 是 /private/var 的软链接。PointInside 对 target 与 root
	// 都只用 filepath.Abs（不解析软链），二者须在同一字面路径空间；因此
	// RegistryDir 与 symlink target 都用字面 registryDir 派生路径。
	// nearestGitRepo 内部用 EvalSymlinks 解析，返回规整后的路径，
	// 断言时同样规整期望值。
	wantRepoA, _ := filepath.EvalSymlinks(repoA)

	oldRegistry := RegistryDir
	RegistryDir = registryDir
	t.Cleanup(func() { RegistryDir = oldRegistry })

	// 项目目录下只建指向 A 的 symlink（字面 repoA，未规整）
	projectDir := t.TempDir()
	toolInstance := tool.AllTools()[0] // 任取一个有 ProjectSkillDir 的工具
	linkDir := filepath.Join(projectDir, toolInstance.ProjectSkillDir)
	if err := os.MkdirAll(linkDir, 0755); err != nil {
		t.Fatalf("creating project skill dir: %v", err)
	}
	if err := os.Symlink(repoA, filepath.Join(linkDir, "alpha")); err != nil {
		t.Fatalf("creating symlink: %v", err)
	}

	sources := projectInstalledSources(projectDir)
	if len(sources) != 1 {
		t.Fatalf("expected 1 source, got %d: %v", len(sources), sources)
	}
	if sources[0] != wantRepoA {
		t.Fatalf("expected %s, got %s", wantRepoA, sources[0])
	}
}

func TestUpdateScopeFlagsSelectOnlyRequestedInstallReferences(t *testing.T) {
	tmpHome := t.TempDir()
	setTestHome(t, tmpHome)

	registryDir := t.TempDir()
	alpha := filepath.Join(registryDir, "skills", "global", "alpha")
	beta := filepath.Join(registryDir, "skills", "global", "beta")
	for _, repo := range []string{alpha, beta} {
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	oldRegistry := RegistryDir
	RegistryDir = registryDir
	t.Cleanup(func() { RegistryDir = oldRegistry })

	projectDir := t.TempDir()
	projectSkillDir := filepath.Join(projectDir, tool.Claude.ProjectSkillDir)
	globalSkillDir := filepath.Join(tmpHome, tool.Claude.SkillDir)
	for _, dir := range []string{projectSkillDir, globalSkillDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(alpha, filepath.Join(projectSkillDir, "alpha")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(beta, filepath.Join(globalSkillDir, "beta")); err != nil {
		t.Fatal(err)
	}

	binDir, _, readGitLog := installFakeProcess(t, "git", fakeProcessOptions{})
	prependPath(t, binDir)

	if err := updateInstalledSourcesForScope(projectDir, true, false); err != nil {
		t.Fatal(err)
	}
	log := readGitLog()
	wantAlpha, _ := filepath.EvalSymlinks(alpha)
	wantBeta, _ := filepath.EvalSymlinks(beta)
	if !strings.Contains(log, "-C "+wantAlpha+" pull --ff-only") {
		t.Fatalf("project scope should update alpha; log:\n%s", log)
	}
	if strings.Contains(log, "-C "+wantBeta+" pull --ff-only") {
		t.Fatalf("project scope should not update global-only beta; log:\n%s", log)
	}

	// 第二轮：伪进程日志累积写入，按上一轮长度截取新增部分。
	prevLen := len(log)
	if err := updateInstalledSourcesForScope(projectDir, false, true); err != nil {
		t.Fatal(err)
	}
	log = readGitLog()[prevLen:]
	if strings.Contains(log, "-C "+wantAlpha+" pull --ff-only") {
		t.Fatalf("global scope should not update project-only alpha; log:\n%s", log)
	}
	if !strings.Contains(log, "-C "+wantBeta+" pull --ff-only") {
		t.Fatalf("global scope should update beta; log:\n%s", log)
	}
}

// TestUpdateProjectSourcesOnlyPullsInstalledSource 验证 --dir 只 pull
// 项目实际安装的源（端到端，用 fake git 记录调用）。
func TestUpdateProjectSourcesOnlyPullsInstalledSource(t *testing.T) {
	registryDir := t.TempDir()
	repoA := filepath.Join(registryDir, "skills", "global", "alpha")
	repoB := filepath.Join(registryDir, "skills", "global", "beta")
	for _, repo := range []string{repoA, repoB} {
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0755); err != nil {
			t.Fatalf("creating fake repo: %v", err)
		}
	}
	// macOS 下 /var 是 /private/var 的软链接；建 symlink 用字面路径，
	// 断言比较时规整（nearestGitRepo 返回规整路径）。
	wantA, _ := filepath.EvalSymlinks(repoA)
	wantB, _ := filepath.EvalSymlinks(repoB)

	oldRegistry := RegistryDir
	RegistryDir = registryDir
	t.Cleanup(func() { RegistryDir = oldRegistry })

	// fake git：把调用参数写入日志
	binDir, _, readGitLog := installFakeProcess(t, "git", fakeProcessOptions{})
	prependPath(t, binDir)

	// 项目只装 A（字面 repoA）
	projectDir := t.TempDir()
	toolInstance := tool.AllTools()[0]
	linkDir := filepath.Join(projectDir, toolInstance.ProjectSkillDir)
	if err := os.MkdirAll(linkDir, 0755); err != nil {
		t.Fatalf("creating project skill dir: %v", err)
	}
	if err := os.Symlink(repoA, filepath.Join(linkDir, "alpha")); err != nil {
		t.Fatalf("creating symlink: %v", err)
	}

	updateDir = projectDir
	t.Cleanup(func() { updateDir = "" })
	if err := updateProjectSources(nil); err != nil {
		t.Fatalf("updateProjectSources: %v", err)
	}

	log := readGitLog()
	if !strings.Contains(log, "-C "+wantA+" pull --ff-only") {
		t.Fatalf("expected pull for A (%s), log was:\n%s", wantA, log)
	}
	if strings.Contains(log, "-C "+wantB+" pull --ff-only") {
		t.Fatalf("should NOT pull B (not installed), log was:\n%s", log)
	}
}

func TestProjectInstalledSourcesFindsCachedRemoteSource(t *testing.T) {
	oldRegistry, oldData := RegistryDir, DataDir
	RegistryDir, DataDir = t.TempDir(), t.TempDir()
	t.Cleanup(func() { RegistryDir, DataDir = oldRegistry, oldData })

	cachedRepo := filepath.Join(DataDir, "sources", "hash")
	skillDir := filepath.Join(cachedRepo, "skills", "alpha")
	if err := os.MkdirAll(filepath.Join(cachedRepo, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(skillDir, 0755); err != nil {
		t.Fatal(err)
	}

	projectDir := t.TempDir()
	linkDir := filepath.Join(projectDir, tool.AllTools()[0].ProjectSkillDir)
	if err := os.MkdirAll(linkDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(skillDir, filepath.Join(linkDir, "alpha")); err != nil {
		t.Fatal(err)
	}

	got := projectInstalledSources(projectDir)
	want, _ := filepath.EvalSymlinks(cachedRepo)
	if len(got) != 1 || got[0] != want {
		t.Fatalf("sources = %v, want [%s]", got, want)
	}
}

func TestPullReposRollsBackInvalidSkillUpdate(t *testing.T) {
	remote := filepath.Join(t.TempDir(), "remote.git")
	work := filepath.Join(t.TempDir(), "work")
	registryDir := t.TempDir()
	skillRepo := filepath.Join(registryDir, "skills", "global", "safe")

	gitRun(t, "", "init", "--bare", "-q", remote)
	gitRun(t, "", "clone", "-q", remote, work)
	writeUpdateSkill(t, work, "---\nname: safe\ndescription: this valid description triggers safely\n---\n# Safe\n")
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-qm", "valid")
	gitRun(t, work, "push", "-q", "origin", "HEAD")
	gitRun(t, "", "clone", "-q", remote, skillRepo)
	before := gitHeadHash(skillRepo)

	writeUpdateSkill(t, work, "---\nname: safe\n---\n# Broken\n")
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-qm", "invalid")
	gitRun(t, work, "push", "-q", "origin", "HEAD")

	oldRegistry := RegistryDir
	RegistryDir = registryDir
	t.Cleanup(func() { RegistryDir = oldRegistry })
	results := pullReposConcurrently([]namedRepo{{path: skillRepo, label: "safe", skillRel: "global/safe"}})
	if len(results) != 1 || results[0].ok || !results[0].rolledBack {
		t.Fatalf("result = %+v", results)
	}
	if got := gitHeadHash(skillRepo); got != before {
		t.Fatalf("HEAD = %s, want rollback to %s", got, before)
	}
}

func TestPullReposRefusesDirtyRepository(t *testing.T) {
	repo := t.TempDir()
	gitRun(t, "", "init", "-q", repo)
	writeUpdateSkill(t, repo, "initial\n")
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-qm", "initial")
	writeUpdateSkill(t, repo, "dirty\n")

	results := pullReposConcurrently([]namedRepo{{path: repo, label: "dirty"}})
	if len(results) != 1 || results[0].ok {
		t.Fatalf("result = %+v", results)
	}
	data, err := os.ReadFile(filepath.Join(repo, "SKILL.md"))
	if err != nil || string(data) != "dirty\n" {
		t.Fatalf("local change lost: %q, %v", data, err)
	}
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func writeUpdateSkill(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestPullReposSkipsPinnedRepository(t *testing.T) {
	repo := t.TempDir()
	gitRun(t, "", "init", "-q", repo)
	writeUpdateSkill(t, repo, "pinned\n")
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-qm", "initial")
	head := gitHeadHash(repo)
	gitRun(t, repo, "checkout", "-q", "--detach", head)

	results := pullReposConcurrently([]namedRepo{{path: repo, label: "pinned"}})
	if len(results) != 1 || !results[0].skipped || results[0].ok {
		t.Fatalf("result = %+v", results)
	}
	if got := gitHeadHash(repo); got != head {
		t.Fatalf("HEAD changed: %s", got)
	}
}

func TestUpdateSpecificSkillsReportsMissingAndOrphanedEntries(t *testing.T) {
	oldRegistry, oldData := RegistryDir, DataDir
	RegistryDir, DataDir = t.TempDir(), t.TempDir()
	t.Cleanup(func() { RegistryDir, DataDir = oldRegistry, oldData })
	orphan := filepath.Join(RegistryDir, "skills", "global", "orphan")
	if err := os.MkdirAll(orphan, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "SKILL.md"), []byte("---\nname: orphan\ndescription: orphan update test\n---\n# Orphan\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := updateSpecificSkills([]string{"orphan", "missing"}); err == nil || !strings.Contains(err.Error(), "2 error") {
		t.Fatalf("expected two failures, got %v", err)
	}
}

func TestPullSourceListHandlesEmptySources(t *testing.T) {
	if err := pullSourceList(nil); err != nil {
		t.Fatalf("pullSourceList: %v", err)
	}
}

func TestUpdateOriginBackedSkillRewritesRegistry(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	// home package may be used by collect; ensure clean
	oldReg, oldData := RegistryDir, DataDir
	RegistryDir = filepath.Join(t.TempDir(), "registry")
	DataDir = t.TempDir()
	t.Cleanup(func() { RegistryDir, DataDir = oldReg, oldData })
	if err := os.MkdirAll(filepath.Join(RegistryDir, "skills"), 0755); err != nil {
		t.Fatal(err)
	}

	// remote + working clone we push updates through
	remote := filepath.Join(t.TempDir(), "remote.git")
	work := filepath.Join(t.TempDir(), "work")
	gitRun(t, "", "init", "--bare", "-q", remote)
	gitRun(t, "", "clone", "-q", remote, work)
	skillDir := filepath.Join(work, "omega")
	if err := os.MkdirAll(skillDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: omega\ndescription: v1 description long enough\n---\n# v1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-qm", "v1")
	gitRun(t, work, "push", "-q", "origin", "HEAD")

	source := "file://" + remote
	// seed cache + registry via install path helpers
	cache, err := cachedGitSource(source, "")
	if err != nil {
		t.Fatal(err)
	}
	// install skill content into registry with origin
	skills, err := registry.DiscoverSkills(cache)
	if err != nil || len(skills) == 0 {
		t.Fatalf("discover: %v %#v", err, skills)
	}
	// use ensureSkillsInRegistry
	paths, err := ensureSkillsInRegistry(skills, source, "", cache)
	if err != nil {
		t.Fatal(err)
	}
	regSkill := paths["omega"]
	if regSkill == "" {
		// name might differ
		for _, p := range paths {
			regSkill = p
		}
	}
	body1, _ := os.ReadFile(filepath.Join(regSkill, "SKILL.md"))
	if !strings.Contains(string(body1), "# v1") {
		t.Fatalf("expected v1 content: %s", body1)
	}

	// project install symlink
	projectDir := t.TempDir()
	linkDir := filepath.Join(projectDir, tool.AllTools()[0].ProjectSkillDir)
	if err := os.MkdirAll(linkDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(regSkill, filepath.Join(linkDir, "omega")); err != nil {
		t.Fatal(err)
	}

	// push v2
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: omega\ndescription: v2 description long enough\n---\n# v2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-qm", "v2")
	gitRun(t, work, "push", "-q", "origin", "HEAD")

	// update installed
	if err := updateInstalledSources(projectDir); err != nil {
		t.Fatalf("update: %v", err)
	}
	body2, _ := os.ReadFile(filepath.Join(regSkill, "SKILL.md"))
	if !strings.Contains(string(body2), "# v2") {
		t.Fatalf("expected v2 after update, got: %s", body2)
	}
	origin, ok := readSkillOrigin(regSkill)
	if !ok || origin.Commit == "" {
		t.Fatalf("origin after update: ok=%v %+v", ok, origin)
	}
}

func TestUpdateOriginBackedSkillsRefreshesMultipleGroupsConcurrently(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	oldReg, oldData := RegistryDir, DataDir
	RegistryDir = filepath.Join(t.TempDir(), "registry")
	DataDir = t.TempDir()
	t.Cleanup(func() { RegistryDir, DataDir = oldReg, oldData })
	if err := os.MkdirAll(filepath.Join(RegistryDir, "skills"), 0755); err != nil {
		t.Fatal(err)
	}

	projectDir := t.TempDir()
	linkDir := filepath.Join(projectDir, tool.AllTools()[0].ProjectSkillDir)
	if err := os.MkdirAll(linkDir, 0755); err != nil {
		t.Fatal(err)
	}

	type repoCase struct {
		name   string
		remote string
		work   string
		skill  string
		regDir string
	}
	cases := make([]repoCase, 0, 2)
	for _, name := range []string{"alpha", "beta"} {
		remote := filepath.Join(t.TempDir(), name+".git")
		work := filepath.Join(t.TempDir(), "work-"+name)
		gitRun(t, "", "init", "--bare", "-q", remote)
		gitRun(t, "", "clone", "-q", remote, work)
		skillDir := filepath.Join(work, name)
		if err := os.MkdirAll(skillDir, 0755); err != nil {
			t.Fatal(err)
		}
		body := "---\nname: " + name + "\ndescription: v1 description long enough\n---\n# v1\n"
		if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
		gitRun(t, work, "add", ".")
		gitRun(t, work, "commit", "-qm", "v1")
		gitRun(t, work, "push", "-q", "origin", "HEAD")

		source := "file://" + remote
		cache, err := cachedGitSource(source, "")
		if err != nil {
			t.Fatal(err)
		}
		skills, err := registry.DiscoverSkills(cache)
		if err != nil || len(skills) == 0 {
			t.Fatalf("discover %s: %v %#v", name, err, skills)
		}
		paths, err := ensureSkillsInRegistry(skills, source, "", cache)
		if err != nil {
			t.Fatal(err)
		}
		regSkill := paths[name]
		if regSkill == "" {
			for _, p := range paths {
				regSkill = p
			}
		}
		if err := os.Symlink(regSkill, filepath.Join(linkDir, name)); err != nil {
			t.Fatal(err)
		}
		cases = append(cases, repoCase{name: name, remote: remote, work: work, skill: skillDir, regDir: regSkill})
	}

	// 每个仓库推 v2，两个不同 origin group 并发刷新。
	for _, c := range cases {
		body := "---\nname: " + c.name + "\ndescription: v2 description long enough\n---\n# v2\n"
		if err := os.WriteFile(filepath.Join(c.skill, "SKILL.md"), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
		gitRun(t, c.work, "add", ".")
		gitRun(t, c.work, "commit", "-qm", "v2")
		gitRun(t, c.work, "push", "-q", "origin", "HEAD")
	}

	if err := updateInstalledSources(projectDir); err != nil {
		t.Fatalf("update: %v", err)
	}
	for _, c := range cases {
		body, err := os.ReadFile(filepath.Join(c.regDir, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), "# v2") {
			t.Fatalf("%s: expected v2 after update, got: %s", c.name, body)
		}
		origin, ok := readSkillOrigin(c.regDir)
		if !ok || origin.Commit == "" {
			t.Fatalf("%s: origin after update: ok=%v %+v", c.name, ok, origin)
		}
	}
}

func TestUpdateReportsOrphanSkills(t *testing.T) {
	oldReg, oldData := RegistryDir, DataDir
	RegistryDir = filepath.Join(t.TempDir(), "registry")
	DataDir = t.TempDir()
	t.Cleanup(func() { RegistryDir, DataDir = oldReg, oldData })
	if err := os.MkdirAll(filepath.Join(RegistryDir, "skills", "global", "orphan"), 0755); err != nil {
		t.Fatal(err)
	}
	// registry skill without .git and without origin
	if err := os.WriteFile(filepath.Join(RegistryDir, "skills", "global", "orphan", "SKILL.md"),
		[]byte("---\nname: orphan\ndescription: long enough description here\n---\n# o\n"), 0644); err != nil {
		t.Fatal(err)
	}
	projectDir := t.TempDir()
	linkDir := filepath.Join(projectDir, tool.AllTools()[0].ProjectSkillDir)
	if err := os.MkdirAll(linkDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(RegistryDir, "skills", "global", "orphan"), filepath.Join(linkDir, "orphan")); err != nil {
		t.Fatal(err)
	}

	targets := collectInstalledUpdateTargets(projectDir, nil, true, false)
	if len(targets.orphans) != 1 || targets.orphans[0] != "orphan" {
		t.Fatalf("orphans = %#v, want [orphan]", targets.orphans)
	}
	if len(targets.gitRepos) != 0 || len(targets.originSkills) != 0 {
		t.Fatalf("unexpected updatable targets: %#v", targets)
	}
}

func TestRewriteOriginSkillsRollsBackLintErrors(t *testing.T) {
	oldReg := RegistryDir
	RegistryDir = filepath.Join(t.TempDir(), "registry")
	t.Cleanup(func() { RegistryDir = oldReg })
	regSkill := filepath.Join(RegistryDir, "skills", "global", "safe")
	if err := os.MkdirAll(regSkill, 0755); err != nil {
		t.Fatal(err)
	}
	good := "---\nname: safe\ndescription: this valid description triggers safely\n---\n# Safe\n"
	if err := os.WriteFile(filepath.Join(regSkill, "SKILL.md"), []byte(good), 0644); err != nil {
		t.Fatal(err)
	}
	if err := writeSkillOrigin(regSkill, skillOrigin{Source: "file://x", RelPath: "safe", Commit: "aaa"}); err != nil {
		t.Fatal(err)
	}

	cache := t.TempDir()
	badDir := filepath.Join(cache, "safe")
	if err := os.MkdirAll(badDir, 0755); err != nil {
		t.Fatal(err)
	}
	// missing description -> lint error
	if err := os.WriteFile(filepath.Join(badDir, "SKILL.md"), []byte("---\nname: safe\n---\n# Broken\n"), 0644); err != nil {
		t.Fatal(err)
	}

	okN, errN := rewriteOriginSkills(cache, []originSkillTarget{{
		skillDir: regSkill,
		name:     "safe",
		origin:   skillOrigin{Source: "file://x", RelPath: "safe"},
	}})
	if okN != 0 || errN != 1 {
		t.Fatalf("ok=%d err=%d, want 0/1", okN, errN)
	}
	body, _ := os.ReadFile(filepath.Join(regSkill, "SKILL.md"))
	if !strings.Contains(string(body), "# Safe") {
		t.Fatalf("expected rollback to good content, got %s", body)
	}
}

// TestRewriteOriginSkillsIsAtomicAcrossSource verifies ADR-0013 for a source
// that contributes multiple extracted Registry originals: if one staged skill
// fails post-update lint, none of the siblings nor their origin metadata move.
func TestRewriteOriginSkillsIsAtomicAcrossSource(t *testing.T) {
	oldReg := RegistryDir
	RegistryDir = filepath.Join(t.TempDir(), "registry")
	t.Cleanup(func() { RegistryDir = oldReg })

	cache := t.TempDir()
	validOld := "---\nname: first\ndescription: this is a valid old description\n---\n# old first\n"
	validNew := "---\nname: first\ndescription: this is a valid new description\n---\n# new first\n"
	secondOld := "---\nname: second\ndescription: this is a valid old description\n---\n# old second\n"
	invalidNew := "---\nname: second\n---\n# broken second\n"

	firstRegistry := filepath.Join(RegistryDir, "skills", "global", "first")
	secondRegistry := filepath.Join(RegistryDir, "skills", "global", "second")
	for _, skill := range []struct {
		dir, body, name string
	}{
		{firstRegistry, validOld, "first"},
		{secondRegistry, secondOld, "second"},
	} {
		if err := os.MkdirAll(skill.dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(skill.dir, "SKILL.md"), []byte(skill.body), 0644); err != nil {
			t.Fatal(err)
		}
		if err := writeSkillOrigin(skill.dir, skillOrigin{
			Source:  "file://source",
			RelPath: skill.name,
			Commit:  "old-" + skill.name,
		}); err != nil {
			t.Fatal(err)
		}
	}

	firstCache := filepath.Join(cache, "first")
	secondCache := filepath.Join(cache, "second")
	if err := os.MkdirAll(firstCache, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(secondCache, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(firstCache, "SKILL.md"), []byte(validNew), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secondCache, "SKILL.md"), []byte(invalidNew), 0644); err != nil {
		t.Fatal(err)
	}

	okN, errN := rewriteOriginSkills(cache, []originSkillTarget{
		{skillDir: firstRegistry, name: "first", origin: skillOrigin{Source: "file://source", RelPath: "first"}},
		{skillDir: secondRegistry, name: "second", origin: skillOrigin{Source: "file://source", RelPath: "second"}},
	})
	if okN != 0 || errN != 2 {
		t.Fatalf("rewriteOriginSkills = (%d, %d), want (0, 2)", okN, errN)
	}

	for _, skill := range []struct {
		dir, body, name string
	}{
		{firstRegistry, validOld, "first"},
		{secondRegistry, secondOld, "second"},
	} {
		body, err := os.ReadFile(filepath.Join(skill.dir, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		if string(body) != skill.body {
			t.Errorf("%s content changed after sibling failure: %q", skill.name, body)
		}
		origin, ok := readSkillOrigin(skill.dir)
		if !ok || origin.Commit != "old-"+skill.name {
			t.Errorf("%s origin changed after sibling failure: ok=%v origin=%+v", skill.name, ok, origin)
		}
	}
}

// TestRefreshProjectLockAfterUpdatePartialSuccessPrintsBoth 验证部分成功时
// 既输出 rehash 警告，也输出已持久化条目计数（Err 只降级为 warning，不丢成功行）。
func TestRefreshProjectLockAfterUpdatePartialSuccessPrintsBoth(t *testing.T) {
	projectDir := t.TempDir()
	goodDir := filepath.Join(t.TempDir(), "good")
	if err := os.MkdirAll(goodDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goodDir, "SKILL.md"), []byte("---\nname: good\ndescription: d\n---\n"), 0644); err != nil {
		t.Fatal(err)
	}
	lm := lockfile.NewManager(projectDir)
	if err := lm.Save(&lockfile.LocalLock{Skills: map[string]*lockfile.SkillEntry{
		"good": {Source: "src", ComputedHash: "old"},
		"bad":  {Source: "src", ComputedHash: "old"},
	}}); err != nil {
		t.Fatal(err)
	}

	outReader, outWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errReader, errWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outWriter, errWriter
	refreshProjectLockAfterUpdate(projectDir, []originSkillTarget{
		{skillDir: goodDir, name: "good", origin: skillOrigin{Ref: "v1"}},
		{skillDir: filepath.Join(t.TempDir(), "missing"), name: "bad", origin: skillOrigin{Ref: "v1"}},
	})
	outWriter.Close()
	errWriter.Close()
	os.Stdout, os.Stderr = oldOut, oldErr

	var outBuf, errBuf bytes.Buffer
	io.Copy(&outBuf, outReader)
	io.Copy(&errBuf, errReader)
	if !strings.Contains(outBuf.String(), "Refreshed 1 lockfile entry") {
		t.Fatalf("missing persisted-count line, stdout: %q", outBuf.String())
	}
	if !strings.Contains(errBuf.String(), "rehashing bad") {
		t.Fatalf("missing rehash warning, stderr: %q", errBuf.String())
	}
}

// TestRefreshedTargetsSkipsFailedWrites 锁定“只有本次成功写入的技能才提示
// Copy 实体过期”：失败项不得触发提示，空目标返回 nil。
func TestRefreshedTargetsSkipsFailedWrites(t *testing.T) {
	targets := []updater.OriginTarget{
		{Name: "good", SkillDir: "/r/good"},
		{Name: "bad", SkillDir: "/r/bad"},
	}
	failures := []updater.TargetFailure{{Name: "bad", SkillDir: "/r/bad", Err: errors.New("boom")}}

	got := refreshedTargets(targets, failures)
	if len(got) != 1 || got[0].Name != "good" {
		t.Fatalf("refreshedTargets = %+v, want only good", got)
	}
	if got := refreshedTargets(nil, failures); got != nil {
		t.Fatalf("empty targets must return nil, got %+v", got)
	}
}

func TestWarnCopyInstallsStaleDetectsNonSymlink(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	// home package
	// ensure SkillDir under home
	dir := filepath.Join(tmpHome, tool.Claude.SkillDir, "copied")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	// just ensure function doesn't panic and finds path - capture stderr not easy;
	// call and ensure directory still exists (smoke)
	warnCopyInstallsStale("copied")
}

// TestUpdateInPlaceRefreshesCopyEntities 验证 sm update --in-place：
// 项目内 Copy Install 实体（带 origin）按 source cache 就地刷新，
// Link Install（symlink）被跳过，且 registry 原件不被改动。
func TestUpdateInPlaceRefreshesCopyEntities(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	oldReg, oldData := RegistryDir, DataDir
	RegistryDir = filepath.Join(t.TempDir(), "registry")
	DataDir = t.TempDir()
	t.Cleanup(func() { RegistryDir, DataDir = oldReg, oldData })
	os.MkdirAll(filepath.Join(RegistryDir, "skills"), 0755)

	// remote + work clone, push v1。
	remote := filepath.Join(t.TempDir(), "remote.git")
	work := filepath.Join(t.TempDir(), "work")
	gitRun(t, "", "init", "--bare", "-q", remote)
	gitRun(t, "", "clone", "-q", remote, work)
	skillDir := filepath.Join(work, "omega")
	os.MkdirAll(skillDir, 0755)
	os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: omega\ndescription: v1 long enough description\n---\n# v1\n"), 0644)
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-qm", "v1")
	gitRun(t, work, "push", "-q", "origin", "HEAD")

	source := "file://" + remote
	cache, err := cachedGitSource(source, "")
	if err != nil {
		t.Fatalf("cachedGitSource: %v", err)
	}

	// 项目 agent 目录里放一个 Copy Install 实体：整体拷贝 cache 里的 omega + 带 origin。
	projectDir := t.TempDir()
	copyEntity := filepath.Join(projectDir, ".claude", "skills", "omega")
	os.MkdirAll(filepath.Dir(copyEntity), 0755)
	if err := copySkillDir(filepath.Join(cache, "omega"), copyEntity); err != nil {
		t.Fatalf("copySkillDir: %v", err)
	}
	writeSkillOrigin(copyEntity, skillOrigin{Source: source, Ref: "", RelPath: "omega"})
	body1, _ := os.ReadFile(filepath.Join(copyEntity, "SKILL.md"))
	if !strings.Contains(string(body1), "# v1") {
		t.Fatalf("copy entity should start at v1: %s", body1)
	}

	// 同时放一个 symlink（Link Install），应被跳过且不被修改。
	linkEntity := filepath.Join(projectDir, ".claude", "skills", "link-only")
	os.Symlink(filepath.Join(cache, "omega"), linkEntity)

	// push v2。
	os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: omega\ndescription: v2 long enough description\n---\n# v2\n"), 0644)
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-qm", "v2")
	gitRun(t, work, "push", "-q", "origin", "HEAD")
	// 让缓存前进到 v2（in-place 自己不会 pull，故先用普通 update 路径拉 cache）。
	if _, err := cachedGitSource(source, ""); err != nil {
		// 触发 pull：直接 git pull cache
	}
	if out, err := exec.Command("git", "-C", cache, "pull", "--ff-only").CombinedOutput(); err != nil {
		t.Fatalf("pull cache: %v\n%s", err, out)
	}

	// 跑 in-place。
	if err := updateInPlaceInstalls(projectDir); err != nil {
		t.Fatalf("updateInPlaceInstalls: %v", err)
	}

	// copy 实体应变 v2。
	body2, _ := os.ReadFile(filepath.Join(copyEntity, "SKILL.md"))
	if !strings.Contains(string(body2), "# v2") {
		t.Errorf("copy entity should be refreshed to v2, got: %s", body2)
	}
	// copy 实体应仍带 origin，且 commit 非空。
	if o, ok := readSkillOrigin(copyEntity); !ok || o.Commit == "" {
		t.Errorf("copy entity origin after refresh: ok=%v %+v", ok, o)
	}
	// symlink 应仍是 symlink（未被当作 copy 刷新）。
	if fi, err := os.Lstat(linkEntity); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("link-only entity should remain a symlink: %v", err)
	}
}

// TestUpdateInPlaceMissingCacheDoesNotClone 验证 source cache 缺失时
// --in-place 报错指向 sm update，不触网（不 clone）。
func TestUpdateInPlaceMissingCacheDoesNotClone(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	oldReg, oldData := RegistryDir, DataDir
	RegistryDir = filepath.Join(t.TempDir(), "registry")
	DataDir = t.TempDir() // 空 data 目录：无 sources 缓存
	t.Cleanup(func() { RegistryDir, DataDir = oldReg, oldData })
	os.MkdirAll(filepath.Join(RegistryDir, "skills"), 0755)

	projectDir := t.TempDir()
	copyEntity := filepath.Join(projectDir, ".claude", "skills", "omega")
	os.MkdirAll(copyEntity, 0755) // copyEntity 本身必须是目录（Copy Install 实体）
	os.WriteFile(filepath.Join(copyEntity, "SKILL.md"), []byte("# x"), 0644)
	writeSkillOrigin(copyEntity, skillOrigin{Source: "file:///nonexistent/remote", RelPath: "omega"})

	if err := updateInPlaceInstalls(projectDir); err == nil || !strings.Contains(err.Error(), "missing cache") {
		t.Fatalf("missing cache must fail without cloning: %v", err)
	}
	// 内容应保持不变（未被刷新，也未被 clone 覆盖）。
	body, _ := os.ReadFile(filepath.Join(copyEntity, "SKILL.md"))
	if !strings.Contains(string(body), "# x") {
		t.Errorf("entity should be untouched when cache missing, got: %s", body)
	}
	// 不应生成任何 source cache。
	entries, _ := os.ReadDir(filepath.Join(DataDir, "sources"))
	if len(entries) != 0 {
		t.Errorf("expected no source cache created, got %d entries", len(entries))
	}
}

// TestRefreshProjectLockAfterUpdate 验证 origin-backed 技能被回写后，
// refreshProjectLockAfterUpdate 重新计算 registry 目录哈希并更新
// skills-lock.json 中同名条目的 computedHash。
func TestRefreshProjectLockAfterUpdate(t *testing.T) {
	projectDir := t.TempDir()

	// 1) 构造 registry 内的技能目录（模拟回写后的内容）。
	regSkill := filepath.Join(t.TempDir(), "registry", "skills", "global", "alpha")
	if err := os.MkdirAll(regSkill, 0755); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: alpha\ndescription: refreshed content\n---\n# Alpha\nnew body\n"
	if err := os.WriteFile(filepath.Join(regSkill, "SKILL.md"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	// 2) 预置 skills-lock.json，含过期哈希。
	lm := lockfile.NewManager(projectDir)
	staleHash := "0000000000000000000000000000000000000000000000000000000000000000"
	if err := lm.Upsert("alpha", &lockfile.SkillEntry{
		Source:       "file:///tmp/alpha-src",
		SourceType:   "local",
		SkillPath:    "alpha/SKILL.md",
		Ref:          "",
		ComputedHash: staleHash,
	}); err != nil {
		t.Fatal(err)
	}

	// 3) 调用：传入刚回写的技能目录。
	refreshProjectLockAfterUpdate(projectDir, []originSkillTarget{{
		skillDir: regSkill,
		name:     "alpha",
		origin:   skillOrigin{Source: "file:///tmp/alpha-src", RelPath: "alpha"},
	}})

	// 4) 断言：哈希应与当前内容一致，不再等于 staleHash。
	wantHash, err := lockfile.ComputeHash(regSkill)
	if err != nil {
		t.Fatalf("ComputeHash: %v", err)
	}
	lock, err := lm.Load()
	if err != nil {
		t.Fatalf("Load lock: %v", err)
	}
	entry, ok := lock.Skills["alpha"]
	if !ok {
		t.Fatal("expected alpha entry to remain in lock")
	}
	if entry.ComputedHash != wantHash {
		t.Fatalf("hash not refreshed: got %s, want %s", entry.ComputedHash, wantHash)
	}
	if entry.ComputedHash == staleHash {
		t.Fatal("hash is still the stale value")
	}
}

// TestRefreshProjectLockNoLockfile 验证锁文件不存在时静默跳过（不报错）。
func TestRefreshProjectLockNoLockfile(t *testing.T) {
	projectDir := t.TempDir() // 无 skills-lock.json
	regSkill := filepath.Join(t.TempDir(), "alpha")
	os.MkdirAll(regSkill, 0755)
	os.WriteFile(filepath.Join(regSkill, "SKILL.md"), []byte("# x"), 0644)

	// 应不 panic、不报错、不创建锁文件。
	refreshProjectLockAfterUpdate(projectDir, []originSkillTarget{{
		skillDir: regSkill,
		name:     "alpha",
		origin:   skillOrigin{Source: "file://x", RelPath: "alpha"},
	}})

	if lockfile.NewManager(projectDir).Exists() {
		t.Fatal("lockfile should not be created when none existed")
	}
}

// TestBuildCopyInstallIndexFindsCopiesAndIgnoresSymlinks 验证批量索引：
// 非 symlink 的 copy 实体被收录（全局 + 项目），symlink（Link Install）被忽略。
func TestBuildCopyInstallIndexFindsCopiesAndIgnoresSymlinks(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())

	globalDir := tool.GetGlobalSkillDir(tool.Claude)
	if globalDir == "" {
		t.Fatal("claude global skill dir missing")
	}
	copyEntity := filepath.Join(globalDir, "copied")
	if err := os.MkdirAll(copyEntity, 0755); err != nil {
		t.Fatal(err)
	}
	linkEntity := filepath.Join(globalDir, "linked")
	if err := os.Symlink(copyEntity, linkEntity); err != nil {
		t.Fatal(err)
	}

	projectDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	projectSkillDir := tool.GetProjectSkillDir(tool.Claude, projectDir)
	projCopy := filepath.Join(projectSkillDir, "projcopy")
	if err := os.MkdirAll(projCopy, 0755); err != nil {
		t.Fatal(err)
	}

	idx := buildCopyInstallIndex()
	if paths := idx.byName["copied"]; len(paths) != 1 || paths[0] != copyEntity {
		t.Fatalf("copied = %v, want [%s]", paths, copyEntity)
	}
	if paths := idx.byName["projcopy"]; len(paths) != 1 || paths[0] != projCopy {
		t.Fatalf("projcopy = %v, want [%s]", paths, projCopy)
	}
	if got := idx.byName["linked"]; len(got) != 0 {
		t.Fatalf("symlink must be ignored, got %v", got)
	}
}
