package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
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
