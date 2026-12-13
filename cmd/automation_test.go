package cmd

import (
	"bytes"
	"encoding/json"
	"github.com/spf13/cobra"
	"github.com/woyin/skills-manager/internal/drift"
	"github.com/woyin/skills-manager/internal/history"
	"github.com/woyin/skills-manager/internal/registry"
	"os"
	"path/filepath"
	"testing"
)

func TestGlobalPathFlagsCannotBeShadowed(t *testing.T) {
	var visit func(*cobra.Command)
	visit = func(c *cobra.Command) {
		for _, child := range c.Commands() {
			for _, name := range []string{"registry", "data", "profiles"} {
				if f := child.Flags().Lookup(name); f != nil && f != rootCmd.PersistentFlags().Lookup(name) {
					t.Errorf("%s shadows --%s", child.CommandPath(), name)
				}
			}
			visit(child)
		}
	}
	visit(rootCmd)
}

func cliJSON(t *testing.T, args ...string) []byte {
	t.Helper()
	cmd, _, err := rootCmd.Find(args)
	if err != nil {
		t.Fatal(err)
	}
	snap := snapshotFlags(t, cmd, rootCmd)
	defer snap.restore()
	stream := snapshotRootStreams(rootCmd)
	defer stream.restore()
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&out)
	rootCmd.SetArgs(append(args, "--json"))
	if err := rootCmd.Execute(); err != nil || !json.Valid(out.Bytes()) {
		t.Fatalf("%v: %v: %s", args, err, out.String())
	}
	return out.Bytes()
}
func TestAutomationBackupAndSync(t *testing.T) {
	isolateCmdGlobals(t)
	isolateAgents(t, "claude")
	isolateEnv(t)
	RegistryDir, DataDir, ProfilesDir = t.TempDir(), t.TempDir(), t.TempDir()
	mkRegistrySkill(t, "demo")
	project := t.TempDir()
	cliJSON(t, "status", "--dir", project)
	cliJSON(t, "diff", "--dir", project, "--check")
	cliJSON(t, "backup", "--name", "test")
	target := filepath.Join(RegistryDir, "skills/global/demo/SKILL.md")
	if err := os.WriteFile(target, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	cliJSON(t, "restore", "test", "--dry-run")
	if data, _ := os.ReadFile(target); string(data) != "changed" {
		t.Fatal("preview wrote file")
	}
	cliJSON(t, "restore", "test")
	if data, err := os.ReadFile(target); err != nil || string(data) == "changed" {
		t.Fatal("restore failed")
	}
	file := filepath.Join(t.TempDir(), "bundle.json")
	cliJSON(t, "sync", "export", file, "--skill", "demo")
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("preview wrote bundle")
	}
	cliJSON(t, "sync", "export", file, "--skill", "demo", "--apply")
	newDir := t.TempDir()
	cliJSON(t, "sync", "import", file, "--registry", newDir, "--apply")
	if _, err := os.Stat(filepath.Join(newDir, "skills/global/demo/SKILL.md")); err != nil {
		t.Fatal(err)
	}
}
func TestAutomationRollback(t *testing.T) {
	isolateCmdGlobals(t)
	setTestHome(t, t.TempDir())
	regDir, data := withTestRegistryUpdate2(t)
	repo := makeGitRepo(t, "demo")
	if err := registerFromSource(registry.New(regDir), repo, "", nil, false, "", false); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(regDir, "skills/global/demo/SKILL.md")
	asset := filepath.Join(filepath.Dir(target), "dist", "tool")
	if err := os.MkdirAll(filepath.Dir(asset), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(asset, []byte("tool"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("local edit"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := updateSpecificSkills([]string{"demo"}); err != nil {
		t.Fatal(err)
	}
	var versions []history.Version
	if err := json.Unmarshal(cliJSON(t, "history", "demo"), &versions); err != nil || len(versions) != 1 {
		t.Fatalf("%v %v", versions, err)
	}
	id := versions[0].ID
	cliJSON(t, "rollback", "demo", id)
	if b, _ := os.ReadFile(target); string(b) == "local edit" {
		t.Fatal("preview wrote version")
	}
	cliJSON(t, "rollback", "demo", id, "--apply")
	if b, _ := os.ReadFile(target); string(b) != "local edit" {
		t.Fatal("rollback did not restore prior content")
	}
	if b, e := os.ReadFile(asset); e != nil || string(b) != "tool" {
		t.Fatal("lost snapshot asset", e)
	}
	if v, e := history.List(data, "demo"); e != nil || len(v) != 2 {
		t.Fatal(v, e)
	}
}

func TestJSONPlanCheckAndApply(t *testing.T) {
	dir := setupPlanCommand(t)
	t.Cleanup(resetPlanFlags())
	mkRegistrySkill(t, "foo")
	if err := os.WriteFile(filepath.Join(dir, ".sm.json"), []byte(`{"skills":["foo"]}`), 0644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	prev := planOut
	planOut = &out
	defer func() { planOut = prev }()
	planDir = dir
	planJSON = true
	planCheck = true
	planApply = false
	if err := runPlanCommand(); err == nil || !json.Valid(out.Bytes()) {
		t.Fatalf("expected unsatisfied JSON plan: %v %s", err, out.String())
	}
	out.Reset()
	planApply = true
	if err := runPlanCommand(); err == nil {
		t.Fatal("check and apply should conflict")
	}
	planCheck = false
	if err := runPlanCommand(); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Applied bool
		Added   []string
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || !result.Applied || len(result.Added) == 0 {
		t.Fatal(out.String())
	}
	r, err := drift.Inspect(t.Context(), dir, dir, dbPath(), RegistryDir)
	if err != nil || r.HasIssues() || len(r.Skills) == 0 {
		t.Fatalf("managed installation missing: %+v %v", r, err)
	}
	path := r.Skills[0].Path
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	r, err = drift.Inspect(t.Context(), dir, dir, dbPath(), RegistryDir)
	if err != nil || !r.HasIssues() {
		t.Fatalf("missing managed install not detected: %+v %v", r, err)
	}
}
