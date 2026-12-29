package cmd

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woyin/skills-manager/internal/tool"
)

func TestSourceCachesProtectsReferencedAndPrunesUnused(t *testing.T) {
	oldData := DataDir
	DataDir = t.TempDir()
	t.Cleanup(func() { DataDir = oldData })
	tmpHome := t.TempDir()
	setTestHome(t, tmpHome)

	makeCacheRepo := func(name string) string {
		t.Helper()
		repo := filepath.Join(DataDir, "sources", name)
		if err := os.MkdirAll(repo, 0755); err != nil {
			t.Fatal(err)
		}
		gitRun(t, "", "init", "-q", repo)
		writeUpdateSkill(t, repo, "cache\n")
		gitRun(t, repo, "add", ".")
		gitRun(t, repo, "commit", "-qm", "initial")
		return repo
	}
	used, unused := makeCacheRepo("used"), makeCacheRepo("unused")
	linkDir := filepath.Join(tmpHome, tool.Codex.SkillDir)
	if err := os.MkdirAll(linkDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(used, filepath.Join(linkDir, "used")); err != nil {
		t.Fatal(err)
	}

	items, err := sourceCaches()
	if err != nil || len(items) != 2 {
		t.Fatalf("items = %+v, %v", items, err)
	}
	for _, item := range items {
		if item.Path == used && item.Refs != 1 {
			t.Fatalf("used refs = %d", item.Refs)
		}
	}
	removed, _, err := pruneSourceCaches(items)
	if err != nil || removed != 1 {
		t.Fatalf("prune = %d, %v", removed, err)
	}
	if _, err := os.Stat(used); err != nil {
		t.Fatalf("used cache removed: %v", err)
	}
	if _, err := os.Stat(unused); !os.IsNotExist(err) {
		t.Fatalf("unused cache still exists: %v", err)
	}
}

func TestWriteSourceCachesShowsModeRefsAndSize(t *testing.T) {
	var out bytes.Buffer
	err := writeSourceCaches(&out, []sourceCache{{Source: "repo", Commit: "abc", Pinned: true, Refs: 2, Size: 2048}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"SOURCE", "repo", "pinned", "2", "2.0 KiB"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output missing %q: %s", want, out.String())
		}
	}
}

// TestSourceCachesSkipsStagingDirs pins the listing contract behind the
// cross-device fix: in-progress clones live inside data/sources/ and are
// dot-prefixed, so they must never appear as (or be pruned as) caches.
// TestSourceCachesGitStateMatchesGitCommands 校验直接解析 .git/HEAD 的结果与
// git 命令语义一致：附分支仓库的 commit 与 pinned=false，detached 仓库的
// commit 与 pinned=true，以及 ref 被打包进 packed-refs 后仍能解析。
func TestSourceCachesGitStateMatchesGitCommands(t *testing.T) {
	oldData := DataDir
	DataDir = t.TempDir()
	t.Cleanup(func() { DataDir = oldData })
	setTestHome(t, t.TempDir())

	root := filepath.Join(DataDir, "sources")
	makeRepo := func(name string) string {
		t.Helper()
		repo := filepath.Join(root, name)
		if err := os.MkdirAll(repo, 0755); err != nil {
			t.Fatal(err)
		}
		gitRun(t, "", "init", "-q", repo)
		writeUpdateSkill(t, repo, "cache\n")
		gitRun(t, repo, "add", ".")
		gitRun(t, repo, "commit", "-qm", "initial")
		return repo
	}
	tracking := makeRepo("tracking")
	pinned := makeRepo("pinned")
	gitRun(t, pinned, "checkout", "-q", "--detach", "HEAD")
	packed := makeRepo("packed")
	gitRun(t, packed, "pack-refs", "--all")

	items, err := sourceCaches()
	if err != nil {
		t.Fatalf("sourceCaches: %v", err)
	}
	byPath := map[string]sourceCache{}
	for _, item := range items {
		byPath[item.Path] = item
	}
	for _, tc := range []struct {
		path       string
		wantPinned bool
	}{
		{tracking, false},
		{pinned, true},
		{packed, false},
	} {
		item, ok := byPath[tc.path]
		if !ok {
			t.Fatalf("missing cache item for %s", tc.path)
		}
		if got, want := item.Commit, shortHash(gitHeadHash(tc.path)); got != want {
			t.Fatalf("%s commit = %q, want git HEAD %q", tc.path, got, want)
		}
		if item.Pinned != tc.wantPinned {
			t.Fatalf("%s pinned = %v, want %v", tc.path, item.Pinned, tc.wantPinned)
		}
	}
}

// TestSourceCachesReusesMetadataCommitWhenHeadUnreadable 校验回退路径：
// 缓存目录的 .git 无法直读 HEAD（如残留的占位目录）时复用 sources-meta 中的
// 非空 commit，不再派生 git rev-parse 子进程，展示语义保持不变。
func TestSourceCachesReusesMetadataCommitWhenHeadUnreadable(t *testing.T) {
	oldData := DataDir
	DataDir = t.TempDir()
	t.Cleanup(func() { DataDir = oldData })
	setTestHome(t, t.TempDir())

	const fullHash = "0123456789abcdef0123456789abcdef01234567"
	name := "legacy-cache"
	repo := filepath.Join(DataDir, "sources", name)
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	metaPath := filepath.Join(DataDir, "sources-meta", name+".json")
	if err := os.MkdirAll(filepath.Dir(metaPath), 0755); err != nil {
		t.Fatal(err)
	}
	writeMeta := "{\"source\":\"owner/repo\",\"ref\":\"v1\",\"commit\":\"" + fullHash + "\"}"
	if err := os.WriteFile(metaPath, []byte(writeMeta), 0644); err != nil {
		t.Fatal(err)
	}

	items, err := sourceCaches()
	if err != nil {
		t.Fatalf("sourceCaches: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
	if items[0].Source != "owner/repo" || items[0].Ref != "v1" {
		t.Fatalf("metadata not applied: %+v", items[0])
	}
	if want := shortHash(fullHash); items[0].Commit != want {
		t.Fatalf("commit = %q, want reused metadata commit %q", items[0].Commit, want)
	}
}

// TestSourceCachesAvoidsGitSubprocesses 用 PATH 中的 git 垫片统计子进程数：
// 元数据齐全的普通缓存仓库列一次不应派生任何 git 子进程（旧实现每个仓库要
// 跑 symbolic-ref 与 rev-parse 两次）。
func TestSourceCachesAvoidsGitSubprocesses(t *testing.T) {
	oldData := DataDir
	DataDir = t.TempDir()
	t.Cleanup(func() { DataDir = oldData })
	setTestHome(t, t.TempDir())

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skipf("git not available: %v", err)
	}

	const repos = 4
	for i := 0; i < repos; i++ {
		name := fmt.Sprintf("repo-%d", i)
		repo := filepath.Join(DataDir, "sources", name)
		if err := os.MkdirAll(repo, 0755); err != nil {
			t.Fatal(err)
		}
		gitRun(t, "", "init", "-q", repo)
		writeUpdateSkill(t, repo, "cache\n")
		gitRun(t, repo, "add", ".")
		gitRun(t, repo, "commit", "-qm", "initial")
		meta := fmt.Sprintf("{\"source\":\"owner/%s\",\"commit\":%q}", name, gitHeadHash(repo))
		metaPath := filepath.Join(DataDir, "sources-meta", name+".json")
		if err := os.MkdirAll(filepath.Dir(metaPath), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(metaPath, []byte(meta), 0644); err != nil {
			t.Fatal(err)
		}
	}

	binDir := t.TempDir()
	counter := filepath.Join(t.TempDir(), "git-calls")
	shim := "#!/bin/sh\necho x >> " + counter + "\nexec " + realGit + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(binDir, "git"), []byte(shim), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	items, err := sourceCaches()
	if err != nil {
		t.Fatalf("sourceCaches: %v", err)
	}
	if len(items) != repos {
		t.Fatalf("items = %d, want %d", len(items), repos)
	}
	data, _ := os.ReadFile(counter)
	if calls := strings.Count(string(data), "x"); calls != 0 {
		t.Fatalf("sourceCaches spawned %d git subprocess(es), want 0", calls)
	}
}

func TestSourceCachesSkipsStagingDirs(t *testing.T) {
	oldData := DataDir
	DataDir = t.TempDir()
	t.Cleanup(func() { DataDir = oldData })
	setTestHome(t, t.TempDir())

	root := filepath.Join(DataDir, "sources")
	staging := filepath.Join(root, ".staging-interrupted", "repo")
	if err := os.MkdirAll(filepath.Join(staging, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(root, "0123456789abcdef")
	if err := os.MkdirAll(filepath.Join(checkout, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "SKILL.md"), []byte("# demo"+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	items, err := sourceCaches()
	if err != nil {
		t.Fatalf("sourceCaches: %v", err)
	}
	if len(items) != 1 || items[0].Path != checkout {
		t.Fatalf("items = %+v, want only %q", items, checkout)
	}
	if _, _, err := pruneSourceCaches(items); err != nil {
		t.Fatalf("prune: %v", err)
	}
	if _, err := os.Stat(staging); err != nil {
		t.Fatalf("prune removed a staging dir: %v", err)
	}
}
