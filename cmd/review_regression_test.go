package cmd

import (
	"github.com/woyin/skills-manager/internal/drift"
	"github.com/woyin/skills-manager/internal/lockfile"
	"github.com/woyin/skills-manager/internal/registry"
	"github.com/woyin/skills-manager/internal/tool"
	"os"
	"path/filepath"
	"testing"
)

func TestReviewProjectCopyKeepsLock(t *testing.T) {
	isolateCmdGlobals(t)
	setTestHome(t, t.TempDir())
	reg, _ := withTestRegistryUpdate2(t)
	repo := makeGitRepo(t, "demo")
	if err := registerFromSource(registry.New(reg), repo, "", nil, false, "", false); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	copyDir := filepath.Join(dir, tool.Claude.ProjectSkillDir, "demo")
	if err := os.MkdirAll(copyDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copyDir, "SKILL.md"), []byte("copy still at previous revision"), 0600); err != nil {
		t.Fatal(err)
	}
	hash, err := lockfile.ComputeHash(copyDir)
	if err != nil {
		t.Fatal(err)
	}
	lm := lockfile.NewManager(dir)
	if err = lm.Upsert("demo", &lockfile.SkillEntry{Source: repo, ComputedHash: hash}); err != nil {
		t.Fatal(err)
	}
	if err = updateInstalledNamedForScope(dir, []string{"demo"}, true, false); err != nil {
		t.Fatal(err)
	}
	lock, err := lm.Load()
	if err != nil || lock.Skills["demo"].ComputedHash != hash {
		t.Fatal("unchanged project copy lost its hash", err)
	}
	if err = os.RemoveAll(copyDir); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(reg, "skills/global/demo")
	if err = os.Symlink(dest, copyDir); err != nil {
		t.Fatal(err)
	}
	if err = updateInstalledNamedForScope(dir, []string{"demo"}, true, false); err != nil {
		t.Fatal(err)
	}
	lock, err = lm.Load()
	if err != nil {
		t.Fatal(err)
	}
	want, err := lockfile.ComputeHash(dest)
	if err != nil || lock.Skills["demo"].ComputedHash != want {
		t.Fatal("linked install lock not refreshed", err)
	}
}
func TestReviewUninstalledHistory(t *testing.T) {
	dir := setupPlanCommand(t)
	mkRegistrySkill(t, "demo")
	p := filepath.Join(dir, tool.Claude.ProjectSkillDir, "demo")
	makeLink(t, p, filepath.Join(RegistryDir, "skills/global/demo"))
	recordRegistryInstall(dir, []string{p})
	r, err := drift.Inspect(t.Context(), dir, dir, dbPath(), RegistryDir)
	if err != nil || len(r.Skills) != 1 {
		t.Fatal(r, err)
	}
	flags := snapshotFlags(t, uninstallCmd)
	defer flags.restore()
	rootCmd.SetArgs([]string{"uninstall", "--project", "--dir", dir, "-s", "demo"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatal(err)
	}
	r, err = drift.Inspect(t.Context(), dir, dir, dbPath(), RegistryDir)
	if err != nil || len(r.Skills) != 0 {
		t.Fatal("history treated as current install", r, err)
	}
	recordRegistryInstall(dir, []string{p})
	r, err = drift.Inspect(t.Context(), dir, dir, dbPath(), RegistryDir)
	if err != nil || len(r.Skills) != 1 || r.Skills[0].Status != "missing" {
		t.Fatal("reinstallation not tracked", r, err)
	}
}
func TestReviewProjectDiscovery(t *testing.T) {
	dir := setupPlanCommand(t)
	mkRegistrySkill(t, "demo")
	dest := filepath.Join(RegistryDir, "skills/global/demo")
	makeLink(t, filepath.Join(dir, "agent/subagents/reviewer/skills/demo"), dest)
	lm := lockfile.NewManager(dir)
	if err := lm.Upsert("demo", &lockfile.SkillEntry{Subagents: []string{"reviewer"}}); err != nil {
		t.Fatal(err)
	}
	targets := collectInstalledUpdateTargets(dir, []string{"demo"}, true, false)
	if len(targets.orphans) != 1 || len(targets.failures) != 0 {
		t.Errorf("missing Eve target: %+v", targets)
	}
	if err := os.WriteFile(lm.Path(), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := updateInstalledSourcesForScope(dir, true, false); err == nil {
		t.Error("invalid lock ignored")
	}
}
