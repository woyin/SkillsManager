// cmd/export_test.go
package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/woyin/skills-manager/internal/prompt"
	"github.com/woyin/skills-manager/internal/registry"
)

func TestExportCmdRegistered(t *testing.T) {
	found := false
	for _, cmd := range rootCmd.Commands() {
		if cmd.Name() == "export" {
			found = true
			break
		}
	}
	if !found {
		t.Error("export command not registered on root command")
	}
}

func TestBuildExportDataIncludesPromptSetsByDefault(t *testing.T) {
	dir := t.TempDir()

	oldReg, oldProf, oldData := RegistryDir, ProfilesDir, DataDir
	RegistryDir = filepath.Join(dir, "registry")
	ProfilesDir = filepath.Join(dir, "profiles")
	DataDir = filepath.Join(dir, "data")
	defer func() {
		RegistryDir, ProfilesDir, DataDir = oldReg, oldProf, oldData
	}()
	for _, path := range []string{
		filepath.Join(RegistryDir, "skills"),
		filepath.Join(RegistryDir, "mcp"),
		ProfilesDir,
	} {
		if err := os.MkdirAll(path, 0755); err != nil {
			t.Fatalf("creating %s: %v", path, err)
		}
	}

	manager := prompt.NewManager(filepath.Join(RegistryDir, "prompts"))
	if err := manager.Save(&prompt.PromptSet{
		Name: "default",
		Prompts: map[string]string{
			"AGENTS.md": "# Agents",
		},
	}); err != nil {
		t.Fatalf("saving prompt set: %v", err)
	}

	data, err := buildExportData(parseIncludeFlags(""))
	if err != nil {
		t.Fatalf("buildExportData failed: %v", err)
	}

	if data.Prompts["default"].Prompts["AGENTS.md"] != "# Agents" {
		t.Fatalf("exported prompt content = %q, want %q", data.Prompts["default"].Prompts["AGENTS.md"], "# Agents")
	}
}

func TestImportCmdRegistered(t *testing.T) {
	found := false
	for _, cmd := range rootCmd.Commands() {
		if cmd.Name() == "import" {
			found = true
			break
		}
	}
	if !found {
		t.Error("import command not registered on root command")
	}
}

func TestParseIncludeFlags(t *testing.T) {
	tests := []struct {
		input    string
		expected map[string]bool
	}{
		{"", map[string]bool{"registry": true, "profiles": true, "projects": true, "prompts": true}},
		{"registry", map[string]bool{"registry": true, "profiles": false, "projects": false, "prompts": false}},
		{"registry,profiles", map[string]bool{"registry": true, "profiles": true, "projects": false, "prompts": false}},
		{"projects", map[string]bool{"registry": false, "profiles": false, "projects": true, "prompts": false}},
		{"prompts", map[string]bool{"registry": false, "profiles": false, "projects": false, "prompts": true}},
	}

	for _, tt := range tests {
		result := parseIncludeFlags(tt.input)
		for k, v := range tt.expected {
			if result[k] != v {
				t.Errorf("parseIncludeFlags(%q)[%q] = %v, want %v", tt.input, k, result[k], v)
			}
		}
	}
}

// ── 导出 provenance 回归（旧缺陷：Registry 副本无 .git，source_url 恒为空）──

// isolateExportImportEnv 把 registry/profiles/data 隔离到临时目录，PATH 只保留
// git，HOME 指向临时目录，并快照 export/import 的包级 flag 状态。
// 必须在测试第一步调用（先快照再赋值）。
func isolateExportImportEnv(t *testing.T) string {
	t.Helper()
	isolateCmdGlobals(t)
	isolatePath(t)
	isolateEnv(t)
	prevExportOutput, prevExportInclude := exportOutput, exportInclude
	prevMerge, prevReplace, prevDry := importMerge, importReplace, importDryRun
	t.Cleanup(func() {
		exportOutput, exportInclude = prevExportOutput, prevExportInclude
		importMerge, importReplace, importDryRun = prevMerge, prevReplace, prevDry
	})

	dir := t.TempDir()
	RegistryDir = filepath.Join(dir, "registry")
	ProfilesDir = filepath.Join(dir, "profiles")
	DataDir = filepath.Join(dir, "data")
	for _, path := range []string{
		filepath.Join(RegistryDir, "skills"),
		filepath.Join(RegistryDir, "mcp"),
		ProfilesDir,
		DataDir,
	} {
		if err := os.MkdirAll(path, 0755); err != nil {
			t.Fatalf("creating %s: %v", path, err)
		}
	}
	return dir
}

// runRootCmd 通过真实 cobra 入口执行一条 sm 命令。
func runRootCmd(t *testing.T, args ...string) error {
	t.Helper()
	rootCmd.SetArgs(args)
	t.Cleanup(func() { rootCmd.SetArgs(nil) })
	return rootCmd.Execute()
}

func findExportedSkill(t *testing.T, data *ExportData, category, name string) registry.ItemDetail {
	t.Helper()
	for _, s := range data.Skills[category] {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("skill %s/%s missing from export: %+v", category, name, data.Skills)
	return registry.ItemDetail{}
}

// TestExportReadsSourceFromRegistryOrigin 验证最终用户报告的场景：sm add 一个
// 本地 demo.git 后，Registry 副本没有 .git，export 仍必须给出可重建的 source_url
// 及其 ref/sub_path/commit。
func TestExportReadsSourceFromRegistryOrigin(t *testing.T) {
	isolateExportImportEnv(t)
	repo := makeGitRepo(t, "demo")

	if err := runRootCmd(t, "add", repo, "--all"); err != nil {
		t.Fatalf("sm add failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(RegistryDir, "skills", "global", "demo", ".git")); !os.IsNotExist(err) {
		t.Fatalf("fixture invalid: registry copy must not contain .git (err=%v)", err)
	}

	data, err := buildExportData(parseIncludeFlags("registry"))
	if err != nil {
		t.Fatalf("buildExportData failed: %v", err)
	}
	got := findExportedSkill(t, data, "global", "demo")
	if got.SourceURL != repo {
		t.Fatalf("source_url = %q, want %q", got.SourceURL, repo)
	}
	if got.SourceKind != string(registry.SourceGit) {
		t.Fatalf("source_kind = %q, want git", got.SourceKind)
	}
	if got.SubPath != "skills/demo" {
		t.Fatalf("sub_path = %q, want skills/demo", got.SubPath)
	}
	if got.RefKind != string(registry.RefDefaultBranch) {
		t.Fatalf("ref_kind = %q, want default-branch", got.RefKind)
	}
	if got.Commit == "" {
		t.Fatal("commit must be recorded so imports can be traced")
	}
}

func TestRedactSourceCredentials(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain https", "https://github.com/o/r.git", "https://github.com/o/r.git"},
		{"userinfo", "https://user:{{SECRET_1}}@github.com/o/r.git", "https://github.com/o/r.git"},
		{"token userinfo", "https://{{SECRET_2}}@gitlab.com/o/r.git", "https://gitlab.com/o/r.git"},
		{"query token", "https://gitlab.com/o/r.git?private_token={{SECRET_3}}", "https://gitlab.com/o/r.git"},
		{"ssh scp form", "git@github.com:o/r.git", "git@github.com:o/r.git"},
		{"local path", "/tmp/demo.git", "/tmp/demo.git"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := redactSourceCredentials(tt.in); got != tt.want {
				t.Fatalf("redactSourceCredentials(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestExportRedactsCredentialedOrigin 确认 origin 里内嵌的凭证不会写进可分享的导出文件。
func TestExportRedactsCredentialedOrigin(t *testing.T) {
	isolateExportImportEnv(t)
	src := filepath.Join(t.TempDir(), "demo")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("---\nname: demo\ndescription: credentialed origin\n---\n# demo\n"), 0644); err != nil {
		t.Fatal(err)
	}
	reg := registry.New(RegistryDir)
	if _, err := reg.Register(src, "", registry.SkillOrigin{
		SourceKind: registry.SourceGit,
		Source:     "https://user:{{SECRET_4}}@github.com/o/r.git",
	}, false); err != nil {
		t.Fatalf("seeding skill: %v", err)
	}

	data, err := buildExportData(parseIncludeFlags("registry"))
	if err != nil {
		t.Fatalf("buildExportData failed: %v", err)
	}
	got := findExportedSkill(t, data, "global", "demo")
	if got.SourceURL != "https://github.com/o/r.git" {
		t.Fatalf("source_url = %q, want credentials stripped", got.SourceURL)
	}
}
