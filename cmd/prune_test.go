package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woyin/skills-manager/internal/history"
	"github.com/woyin/skills-manager/internal/registry"
)

func seedHistory(t *testing.T, data, name string, contents ...string) []string {
	t.Helper()
	src := t.TempDir()
	for _, c := range contents {
		if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte(c), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := history.Save(data, name, src); err != nil {
			t.Fatal(err)
		}
	}
	versions, err := history.List(data, name)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(versions))
	for _, v := range versions {
		ids = append(ids, v.ID)
	}
	return ids
}

// runCLIWithProcessStreams 让 Cobra 使用进程默认输出流，并捕获进程级
// stdout/stderr。cliJSON 只替换 Cobra 的输出流，因此抓不到直接写 os.Stdout
// 的行——而 --json 污染正是从这里漏出去的。
func runCLIWithProcessStreams(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	cmd, _, err := rootCmd.Find(args)
	if err != nil {
		t.Fatal(err)
	}
	snap := snapshotFlags(t, cmd, rootCmd)
	defer snap.restore()
	stream := snapshotRootStreams(rootCmd)
	defer stream.restore()

	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	rootCmd.SetOut(nil)
	rootCmd.SetErr(nil)
	rootCmd.SetArgs(args)
	execErr := rootCmd.Execute()
	outW.Close()
	errW.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	var outBuf, errBuf bytes.Buffer
	io.Copy(&outBuf, outR)
	io.Copy(&errBuf, errR)
	outR.Close()
	errR.Close()
	return outBuf.String(), errBuf.String(), execErr
}

func TestPruneCommandPreviewAndApply(t *testing.T) {
	isolateCmdGlobals(t)
	isolateEnv(t)
	RegistryDir, DataDir, ProfilesDir = t.TempDir(), t.TempDir(), t.TempDir()
	ids := seedHistory(t, DataDir, "demo", "a", "b", "c")

	var report history.PruneReport
	if err := json.Unmarshal(cliJSON(t, "prune", "demo"), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Entries) != 0 || report.Removed != 0 {
		t.Fatalf("preview without limits = %+v", report)
	}

	if err := history.SaveRetention(DataDir, history.Retention{MaxVersions: 2}); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(cliJSON(t, "prune", "demo"), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Entries) != 1 || report.Removed != 0 || report.Kept != 2 {
		t.Fatalf("configured preview = %+v", report)
	}
	if versions, _ := history.List(DataDir, "demo"); len(versions) != 3 {
		t.Fatalf("preview deleted snapshot(s): %d", len(versions))
	}

	if err := json.Unmarshal(cliJSON(t, "prune", "demo", "--apply"), &report); err != nil {
		t.Fatal(err)
	}
	if report.Removed != 1 {
		t.Fatalf("apply = %+v", report)
	}
	left, err := history.List(DataDir, "demo")
	if err != nil || len(left) != 2 || left[0].ID != ids[0] {
		t.Fatalf("apply kept = %+v, %v", left, err)
	}

	// One-off flag overrides the stored limit without persisting it.
	if err := json.Unmarshal(cliJSON(t, "prune", "demo", "--apply", "--max-versions", "1"), &report); err != nil {
		t.Fatal(err)
	}
	if report.Removed != 1 {
		t.Fatalf("flag override = %+v", report)
	}
	if cfg, err := history.LoadRetention(DataDir); err != nil || cfg.MaxVersions != 2 {
		t.Fatalf("override persisted: %+v, %v", cfg, err)
	}
	if versions, _ := history.List(DataDir, "demo"); len(versions) != 1 {
		t.Fatalf("flag override kept %d", len(versions))
	}
}

func TestRetentionCommandPersistsConfig(t *testing.T) {
	isolateCmdGlobals(t)
	isolateEnv(t)
	RegistryDir, DataDir, ProfilesDir = t.TempDir(), t.TempDir(), t.TempDir()

	var cfg history.Retention
	if err := json.Unmarshal(cliJSON(t, "retention"), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Automatic || cfg.MaxVersions != 0 || cfg.MaxBytes != 0 {
		t.Fatalf("defaults = %+v", cfg)
	}
	if err := json.Unmarshal(cliJSON(t, "retention", "--auto", "--max-versions", "3", "--max-bytes", "2048"), &cfg); err != nil {
		t.Fatal(err)
	}
	saved, err := history.LoadRetention(DataDir)
	if err != nil || !saved.Automatic || saved.MaxVersions != 3 || saved.MaxBytes != 2048 || saved != cfg {
		t.Fatalf("saved = %+v, %v (reported %+v)", saved, err, cfg)
	}
	if err := json.Unmarshal(cliJSON(t, "retention", "--auto=false"), &cfg); err != nil {
		t.Fatal(err)
	}
	if saved, err := history.LoadRetention(DataDir); err != nil || saved.Automatic || saved.MaxVersions != 3 || saved.MaxBytes != 2048 {
		t.Fatalf("after disable = %+v, %v", saved, err)
	}
}

func TestPruneHistoryAfterUpdateHonoursOptInAndFailure(t *testing.T) {
	isolateCmdGlobals(t)
	isolateEnv(t)
	RegistryDir, DataDir, ProfilesDir = t.TempDir(), t.TempDir(), t.TempDir()
	seedHistory(t, DataDir, "demo", "a", "b", "c")

	pruneHistory([]string{"demo"}, false)
	if versions, _ := history.List(DataDir, "demo"); len(versions) != 3 {
		t.Fatalf("automatic off pruned: %d", len(versions))
	}

	if err := history.SaveRetention(DataDir, history.Retention{Automatic: true, MaxVersions: 1}); err != nil {
		t.Fatal(err)
	}
	pruneHistory([]string{"demo"}, true)
	if versions, _ := history.List(DataDir, "demo"); len(versions) != 3 {
		t.Fatalf("failed update pruned: %d", len(versions))
	}
	pruneHistory([]string{"demo"}, false)
	if versions, _ := history.List(DataDir, "demo"); len(versions) != 1 {
		t.Fatalf("successful update kept %d", len(versions))
	}
}

func TestUpdateAutoPruneEndToEnd(t *testing.T) {
	isolateCmdGlobals(t)
	setTestHome(t, t.TempDir())
	isolateEnv(t)
	regDir, data := withTestRegistryUpdate2(t)
	repo := makeGitRepo(t, "demo")
	if err := registerFromSource(registry.New(regDir), repo, "", nil, false, "", false); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(regDir, "skills/global/demo/SKILL.md")
	for _, content := range []string{"edit one", "edit two", "edit three"} {
		if err := os.WriteFile(target, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if err := updateSpecificSkills([]string{"demo"}); err != nil {
			t.Fatal(err)
		}
	}
	versions, err := history.List(data, "demo")
	if err != nil || len(versions) < 3 {
		t.Fatalf("snapshots = %d, %v", len(versions), err)
	}

	// 只设上限、未开启自动清理：更新成功后也不得删除任何快照。
	if err := history.SaveRetention(data, history.Retention{MaxVersions: 2}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("edit four"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := updateSpecificSkills([]string{"demo"}); err != nil {
		t.Fatal(err)
	}
	manual, err := history.List(data, "demo")
	if err != nil || len(manual) <= len(versions) {
		t.Fatalf("automatic off pruned: %d -> %d, %v", len(versions), len(manual), err)
	}

	// 显式开启后：更新事务成功即清理到上限，最新回滚点仍可解析。
	if err := history.SaveRetention(data, history.Retention{Automatic: true, MaxVersions: 2}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("edit five"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := updateSpecificSkills([]string{"demo"}); err != nil {
		t.Fatal(err)
	}
	final, err := history.List(data, "demo")
	if err != nil || len(final) != 2 {
		t.Fatalf("final = %+v, %v", final, err)
	}
	if _, err := history.Resolve(data, "demo", final[0].ID); err != nil {
		t.Fatalf("newest rollback point unresolved: %v", err)
	}
}

func TestRollbackAutoPrunesAfterSuccess(t *testing.T) {
	isolateCmdGlobals(t)
	setTestHome(t, t.TempDir())
	isolateEnv(t)
	regDir, data := withTestRegistryUpdate2(t)
	repo := makeGitRepo(t, "demo")
	if err := registerFromSource(registry.New(regDir), repo, "", nil, false, "", false); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(regDir, "skills/global/demo/SKILL.md")
	for _, content := range []string{"edit one", "edit two"} {
		if err := os.WriteFile(target, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if err := updateSpecificSkills([]string{"demo"}); err != nil {
			t.Fatal(err)
		}
	}
	versions, err := history.List(data, "demo")
	if err != nil || len(versions) < 2 {
		t.Fatalf("snapshots = %+v, %v", versions, err)
	}
	oldest := versions[len(versions)-1].ID
	if err := history.SaveRetention(data, history.Retention{Automatic: true, MaxVersions: 1}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("edit three"), 0600); err != nil {
		t.Fatal(err)
	}

	var res map[string]any
	if err := json.Unmarshal(cliJSON(t, "rollback", "demo", oldest, "--apply"), &res); err != nil {
		t.Fatal(err)
	}
	if res["applied"] != true {
		t.Fatalf("rollback = %v", res)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "edit one" {
		t.Fatalf("rollback content = %q, %v", b, err)
	}
	left, err := history.List(data, "demo")
	if err != nil || len(left) != 1 {
		t.Fatalf("after rollback = %+v, %v", left, err)
	}
	if _, err := history.Resolve(data, "demo", left[0].ID); err != nil {
		t.Fatalf("post-rollback snapshot unresolved: %v", err)
	}
}

// TestRollbackJSONStdoutStaysPureWhenAutoPruneRuns 锁定：rollback --apply --json
// 触发自动清理时，stdout 必须仍是可解析的纯 JSON；清理提示走 stderr。
func TestRollbackJSONStdoutStaysPureWhenAutoPruneRuns(t *testing.T) {
	isolateCmdGlobals(t)
	setTestHome(t, t.TempDir())
	isolateEnv(t)
	regDir, data := withTestRegistryUpdate2(t)
	repo := makeGitRepo(t, "demo")
	if err := registerFromSource(registry.New(regDir), repo, "", nil, false, "", false); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(regDir, "skills/global/demo/SKILL.md")
	for _, content := range []string{"edit one", "edit two"} {
		if err := os.WriteFile(target, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if err := updateSpecificSkills([]string{"demo"}); err != nil {
			t.Fatal(err)
		}
	}
	versions, err := history.List(data, "demo")
	if err != nil || len(versions) < 2 {
		t.Fatalf("snapshots = %+v, %v", versions, err)
	}
	oldest := versions[len(versions)-1].ID
	if err := history.SaveRetention(data, history.Retention{Automatic: true, MaxVersions: 1}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("edit three"), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := history.List(data, "demo")
	if err != nil || len(before) < 2 {
		t.Fatalf("pre-rollback snapshots = %+v, %v", before, err)
	}

	stdout, stderr, err := runCLIWithProcessStreams(t, "rollback", "demo", oldest, "--apply", "--json")
	if err != nil {
		t.Fatalf("rollback failed: %v (stdout %q, stderr %q)", err, stdout, stderr)
	}
	if !json.Valid([]byte(stdout)) {
		t.Fatalf("stdout is not pure JSON: %q (stderr %q)", stdout, stderr)
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatal(err)
	}
	if res["applied"] != true {
		t.Fatalf("rollback = %v", res)
	}
	if !strings.Contains(stderr, "Pruned") {
		t.Fatalf("cleanup notice missing from stderr: %q", stderr)
	}
	left, err := history.List(data, "demo")
	if err != nil || len(left) >= len(before) {
		t.Fatalf("automatic cleanup did not run: %d -> %d (%v)", len(before), len(left), err)
	}
}

func TestPruneCommandWithoutNamesCoversWholeHistory(t *testing.T) {
	isolateCmdGlobals(t)
	isolateEnv(t)
	RegistryDir, DataDir, ProfilesDir = t.TempDir(), t.TempDir(), t.TempDir()
	seedHistory(t, DataDir, "alpha", "a", "b")
	seedHistory(t, DataDir, "beta", "c", "d")
	if err := history.SaveRetention(DataDir, history.Retention{MaxVersions: 1}); err != nil {
		t.Fatal(err)
	}
	var report history.PruneReport
	if err := json.Unmarshal(cliJSON(t, "prune"), &report); err != nil {
		t.Fatal(err)
	}
	if report.Skills != 2 || len(report.Entries) != 2 || report.Removed != 0 {
		t.Fatalf("whole-history preview = %+v", report)
	}
	if err := json.Unmarshal(cliJSON(t, "prune", "--apply"), &report); err != nil {
		t.Fatal(err)
	}
	if report.Removed != 2 {
		t.Fatalf("whole-history apply = %+v", report)
	}
	for _, name := range []string{"alpha", "beta"} {
		if versions, _ := history.List(DataDir, name); len(versions) != 1 {
			t.Fatalf("%s kept %d snapshot(s)", name, len(versions))
		}
	}
}
