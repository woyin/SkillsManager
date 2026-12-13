package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woyin/skills-manager/internal/db"
	"github.com/woyin/skills-manager/internal/profile"
	"github.com/woyin/skills-manager/internal/prompt"
	"github.com/woyin/skills-manager/internal/registry"
)

func TestPrintImportPreview(t *testing.T) {
	data := &ExportData{
		Skills: map[string][]registry.ItemDetail{
			"global": {
				{Name: "skill-a", Path: "/path/a"},
			},
		},
		MCP: []registry.ItemDetail{
			{Name: "mcp-x", Path: "/path/x"},
		},
		Profiles: map[string]*profile.Config{
			"cloudflare": {Skills: []string{"s1"}, MCP: []string{"m1"}},
		},
		Projects: []db.Project{
			{Path: "/project/a", Profile: "cloudflare"},
		},
	}

	err := printImportPreview(data)
	if err != nil {
		t.Fatalf("printImportPreview failed: %v", err)
	}
}

func TestPrintImportPreviewEmpty(t *testing.T) {
	data := &ExportData{}

	err := printImportPreview(data)
	if err != nil {
		t.Fatalf("printImportPreview failed on empty data: %v", err)
	}
}

func TestPerformImportSkillsAndProfiles(t *testing.T) {
	dir := t.TempDir()

	// Override global paths
	oldReg, oldProf, oldData := RegistryDir, ProfilesDir, DataDir
	RegistryDir = filepath.Join(dir, "registry")
	ProfilesDir = filepath.Join(dir, "profiles")
	DataDir = filepath.Join(dir, "data")
	defer func() {
		RegistryDir, ProfilesDir, DataDir = oldReg, oldProf, oldData
	}()

	// Create a source skill to import from
	sourceDir := filepath.Join(dir, "source-skill")
	if err := os.MkdirAll(sourceDir, 0755); err != nil {
		t.Fatalf("creating source: %v", err)
	}
	os.WriteFile(filepath.Join(sourceDir, "SKILL.md"), []byte("# Test Skill"), 0644)

	data := &ExportData{
		Profiles: map[string]*profile.Config{
			"test-prof": {Skills: []string{"s1"}, MCP: []string{"m1"}},
		},
	}

	err := performImport(data)
	if err != nil {
		t.Fatalf("performImport failed: %v", err)
	}

	// Verify profile was created
	loader := profile.NewLoader(ProfilesDir)
	p, err := loader.Load("test-prof")
	if err != nil {
		t.Fatalf("Profile should exist after import: %v", err)
	}
	if len(p.Skills) != 1 || p.Skills[0] != "s1" {
		t.Errorf("Profile skills mismatch: %v", p.Skills)
	}
}

func TestPerformImportEmptyData(t *testing.T) {
	dir := t.TempDir()

	oldReg, oldProf, oldData := RegistryDir, ProfilesDir, DataDir
	RegistryDir = filepath.Join(dir, "registry")
	ProfilesDir = filepath.Join(dir, "profiles")
	DataDir = filepath.Join(dir, "data")
	defer func() {
		RegistryDir, ProfilesDir, DataDir = oldReg, oldProf, oldData
	}()

	data := &ExportData{}
	err := performImport(data)
	if err != nil {
		t.Fatalf("performImport with empty data should succeed: %v", err)
	}
}

func TestPerformImportProjectsWithDB(t *testing.T) {
	dir := t.TempDir()

	oldReg, oldProf, oldData := RegistryDir, ProfilesDir, DataDir
	RegistryDir = filepath.Join(dir, "registry")
	ProfilesDir = filepath.Join(dir, "profiles")
	DataDir = filepath.Join(dir, "data")
	defer func() {
		RegistryDir, ProfilesDir, DataDir = oldReg, oldProf, oldData
	}()

	data := &ExportData{
		Projects: []db.Project{
			{Path: "/imported/project", Profile: "cloudflare", ExtraSkills: []string{"sk1"}},
		},
	}

	err := performImport(data)
	if err != nil {
		t.Fatalf("performImport failed: %v", err)
	}

	// Verify project was imported
	database, err := openDB()
	if err != nil {
		t.Fatalf("Open db failed: %v", err)
	}
	defer database.Close()

	projects, err := database.GetAllProjects()
	if err != nil {
		t.Fatalf("GetAllProjects failed: %v", err)
	}
	if len(projects) != 1 {
		t.Fatalf("Expected 1 project, got %d", len(projects))
	}
	if projects[0].Profile != "cloudflare" {
		t.Errorf("Expected profile 'cloudflare', got '%s'", projects[0].Profile)
	}
}

func TestPerformImportPromptSets(t *testing.T) {
	dir := t.TempDir()

	oldReg, oldProf, oldData := RegistryDir, ProfilesDir, DataDir
	RegistryDir = filepath.Join(dir, "registry")
	ProfilesDir = filepath.Join(dir, "profiles")
	DataDir = filepath.Join(dir, "data")
	defer func() {
		RegistryDir, ProfilesDir, DataDir = oldReg, oldProf, oldData
	}()

	data := &ExportData{
		Prompts: map[string]*prompt.PromptSet{
			"default": {
				Name: "default",
				Prompts: map[string]string{
					"AGENTS.md": "# Agents",
				},
			},
		},
	}

	if err := performImport(data); err != nil {
		t.Fatalf("performImport failed: %v", err)
	}

	manager := prompt.NewManager(filepath.Join(RegistryDir, "prompts"))
	loaded, err := manager.Load("default")
	if err != nil {
		t.Fatalf("prompt set should exist after import: %v", err)
	}
	if loaded.Prompts["AGENTS.md"] != "# Agents" {
		t.Fatalf("imported prompt content = %q, want %q", loaded.Prompts["AGENTS.md"], "# Agents")
	}
}

func TestPerformImportReplaceReplacesSkillProfilePromptAndProject(t *testing.T) {
	dir := t.TempDir()
	oldReg, oldProf, oldData := RegistryDir, ProfilesDir, DataDir
	oldMerge, oldReplace := importMerge, importReplace
	RegistryDir = filepath.Join(dir, "registry")
	ProfilesDir = filepath.Join(dir, "profiles")
	DataDir = filepath.Join(dir, "data")
	importMerge, importReplace = true, true
	t.Cleanup(func() {
		RegistryDir, ProfilesDir, DataDir = oldReg, oldProf, oldData
		importMerge, importReplace = oldMerge, oldReplace
	})

	oldSource := filepath.Join(dir, "old-skill")
	newSource := filepath.Join(dir, "new-skill")
	for _, source := range []string{oldSource, newSource} {
		if err := os.MkdirAll(source, 0755); err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(source)
		if err := os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: import replace test skill\n---\n# "+name+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	reg := registry.New(RegistryDir)
	if err := reg.AddSkill(oldSource, "global", ""); err != nil {
		t.Fatalf("seeding old skill: %v", err)
	}
	oldMCP := filepath.Join(dir, "old-mcp.json")
	newMCP := filepath.Join(dir, "new-mcp.json")
	for _, path := range []string{oldMCP, newMCP} {
		if err := os.WriteFile(path, []byte(`{"mcpServers":{"demo":{"type":"http","url":"https://example.test"}}}`), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.AddMCP(oldMCP); err != nil {
		t.Fatalf("seeding old MCP: %v", err)
	}
	if err := profile.NewLoader(ProfilesDir).Save("old", &profile.Config{}); err != nil {
		t.Fatal(err)
	}
	if err := prompt.NewManager(filepath.Join(RegistryDir, "prompts")).Save(&prompt.PromptSet{Name: "old", Prompts: map[string]string{"old.md": "old"}}); err != nil {
		t.Fatal(err)
	}
	database, err := openDB()
	if err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertProject(filepath.Join(dir, "old-project"), "old", nil, nil); err != nil {
		database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	data := &ExportData{
		Skills: map[string][]registry.ItemDetail{
			"global": {{Name: "new-skill", SourceURL: newSource}},
		},
		MCP:      []registry.ItemDetail{{Name: "new-mcp", SourceURL: newMCP}},
		Profiles: map[string]*profile.Config{"new": {Skills: []string{"new-skill"}}},
		Prompts:  map[string]*prompt.PromptSet{"new": {Name: "new", Prompts: map[string]string{"new.md": "new"}}},
		Projects: []db.Project{{Path: filepath.Join(dir, "new-project"), Profile: "new"}},
	}
	if err := performImport(data); err != nil {
		t.Fatalf("performImport replace: %v", err)
	}
	if old, _ := reg.FindSkillDir("old-skill"); old != "" {
		t.Fatalf("old skill was not removed: %s", old)
	}
	if added, _ := reg.FindSkillDir("new-skill"); added == "" {
		t.Fatal("new skill was not imported")
	}
	if names, _ := reg.ListMCP(); len(names) != 1 || names[0] != "new-mcp" {
		t.Fatalf("MCP after replace = %v, want [new-mcp]", names)
	}
	if _, err := profile.NewLoader(ProfilesDir).Load("old"); err == nil {
		t.Fatal("old profile was not removed")
	}
	if _, err := prompt.NewManager(filepath.Join(RegistryDir, "prompts")).Load("old"); err == nil {
		t.Fatal("old prompt set was not removed")
	}
}

// ── 技能来源缺失回归（真实 git CLI，隔离 registry/data）──

// makeImportGitRepo 造一个含根 SKILL.md 与 skills/<deep>/SKILL.md 的本地 git 仓库。
func makeImportGitRepo(t *testing.T, deep string) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "multi.git")
	if err := os.MkdirAll(repo, 0755); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repo, "init", "-q", "-b", "main")
	gitCmd(t, repo, "config", "user.email", "t@example.com")
	gitCmd(t, repo, "config", "user.name", "T")
	write := func(rel, name string) {
		t.Helper()
		dir := filepath.Join(repo, rel)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		body := "---\nname: " + name + "\ndescription: import regression skill for " + name + "\n---\n# " + name + "\n"
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("", "root-skill")
	write(filepath.Join("skills", deep), deep)
	gitCmd(t, repo, "add", "-A")
	gitCmd(t, repo, "commit", "-qm", "v1")
	return repo
}

// TestImportRebuildsRegistrySkillFromProvenance 是用户报告场景的端到端回归：
// sm add 本地 demo.git → sm export → 全新 registry 上 sm import，来源必须能还原。
func TestImportRebuildsRegistrySkillFromProvenance(t *testing.T) {
	isolateExportImportEnv(t)
	importMerge, importReplace = true, false

	repo := makeGitRepo(t, "demo")
	if err := runRootCmd(t, "add", repo, "--all"); err != nil {
		t.Fatalf("sm add failed: %v", err)
	}
	bundle := filepath.Join(t.TempDir(), "export.json")
	if err := runRootCmd(t, "export", "-o", bundle); err != nil {
		t.Fatalf("sm export failed: %v", err)
	}

	fresh := filepath.Join(t.TempDir(), "fresh-registry")
	if err := os.MkdirAll(fresh, 0755); err != nil {
		t.Fatal(err)
	}
	RegistryDir = fresh
	if err := runRootCmd(t, "import", bundle); err != nil {
		t.Fatalf("sm import failed: %v", err)
	}

	reg := registry.New(RegistryDir)
	skillDir, err := reg.FindSkillDir("demo")
	if err != nil || skillDir == "" {
		t.Fatalf("demo skill not imported: %v", err)
	}
	read := reg.ReadOrigin(skillDir)
	if !read.Valid {
		t.Fatalf("imported skill has no origin: %+v", read)
	}
	if read.Origin.SourceKind != registry.SourceGit || read.Origin.Source != repo {
		t.Fatalf("imported origin = %+v, want git %q", read.Origin, repo)
	}
	if read.Origin.SubPath != "skills/demo" {
		t.Fatalf("imported sub_path = %q, want skills/demo", read.Origin.SubPath)
	}
	if read.Origin.Commit == "" {
		t.Fatal("imported origin must record a commit")
	}
}

// TestImportRefusesMissingSourceBeforeReplaceClearsRegistry 确认 --replace 在校验
// 失败时完全不改动现有 registry（旧实现先清空再静默跳过）。
func TestImportRefusesMissingSourceBeforeReplaceClearsRegistry(t *testing.T) {
	isolateExportImportEnv(t)
	importMerge, importReplace = false, true

	seed := filepath.Join(t.TempDir(), "keep-me")
	if err := os.MkdirAll(seed, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "SKILL.md"), []byte("---\nname: keep-me\ndescription: existing registry skill that must survive\n---\n# keep-me\n"), 0644); err != nil {
		t.Fatal(err)
	}
	reg := registry.New(RegistryDir)
	if _, err := reg.Register(seed, "", registry.SkillOrigin{SourceKind: registry.SourceLocalSnapshot, Source: seed}, false); err != nil {
		t.Fatalf("seeding registry: %v", err)
	}

	data := &ExportData{Skills: map[string][]registry.ItemDetail{
		"global": {{Name: "ghost", Category: "global"}},
	}}
	err := performImport(data)
	if err == nil {
		t.Fatal("import must fail when a skill has no reconstructible source")
	}
	if !strings.Contains(err.Error(), "sm sync") {
		t.Fatalf("error should point at `sm sync` for offline transfer, got: %v", err)
	}
	if dir, _ := reg.FindSkillDir("keep-me"); dir == "" {
		t.Fatal("--replace cleared the registry even though validation failed")
	}
}

// TestImportProfileOnlyReplaceKeepsUnprovidedSkills 确认旧配置文件只带 profiles 时
// --replace 不会清空未提供的技能（避免误删）。
func TestImportProfileOnlyReplaceKeepsUnprovidedSkills(t *testing.T) {
	isolateExportImportEnv(t)
	importMerge, importReplace = false, true

	seed := filepath.Join(t.TempDir(), "keep-me")
	if err := os.MkdirAll(seed, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "SKILL.md"), []byte("---\nname: keep-me\ndescription: existing registry skill that must survive\n---\n# keep-me\n"), 0644); err != nil {
		t.Fatal(err)
	}
	reg := registry.New(RegistryDir)
	if _, err := reg.Register(seed, "", registry.SkillOrigin{SourceKind: registry.SourceLocalSnapshot, Source: seed}, false); err != nil {
		t.Fatalf("seeding registry: %v", err)
	}

	data := &ExportData{Profiles: map[string]*profile.Config{
		"team": {Skills: []string{"keep-me"}},
	}}
	if err := performImport(data); err != nil {
		t.Fatalf("profile-only import failed: %v", err)
	}
	if dir, _ := reg.FindSkillDir("keep-me"); dir == "" {
		t.Fatal("profile-only --replace must not remove skills the file does not provide")
	}
}

// TestImportRespectsSubPathInsteadOfWholeRepo 确认带 sub_path 的条目导入的是子目录
// 技能，而不是把含根 SKILL.md 的整仓当作技能导入。
func TestImportRespectsSubPathInsteadOfWholeRepo(t *testing.T) {
	isolateExportImportEnv(t)
	importMerge, importReplace = true, false

	repo := makeImportGitRepo(t, "deep-skill")
	reg := registry.New(RegistryDir)
	deepDir := filepath.Join(repo, "skills", "deep-skill")
	if _, err := reg.Register(deepDir, "global", registry.SkillOrigin{
		SourceKind: registry.SourceGit,
		Source:     repo,
		Ref:        "main",
		RefKind:    registry.RefBranch,
		SubPath:    "skills/deep-skill",
	}, false); err != nil {
		t.Fatalf("seeding sub-path skill: %v", err)
	}

	data, err := buildExportData(parseIncludeFlags("registry"))
	if err != nil {
		t.Fatalf("buildExportData failed: %v", err)
	}
	RegistryDir = filepath.Join(t.TempDir(), "fresh-registry")
	if err := os.MkdirAll(RegistryDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := performImport(data); err != nil {
		t.Fatalf("performImport failed: %v", err)
	}

	fresh := registry.New(RegistryDir)
	if dir, _ := fresh.FindSkillDir("deep-skill"); dir == "" {
		t.Fatal("sub-path skill was not imported")
	}
	if dir, _ := fresh.FindSkillDir("root-skill"); dir != "" {
		t.Fatalf("whole repo was imported as a skill: %s", dir)
	}
}

// TestImportLegacyExportWithoutProvenance 覆盖旧导出格式：只有 source_url 与 name，
// 没有 source_kind/sub_path。必须按技能名在来源里定位，不能整仓导入。
func TestImportLegacyExportWithoutProvenance(t *testing.T) {
	isolateExportImportEnv(t)
	importMerge, importReplace = true, false

	repo := makeImportGitRepo(t, "deep-skill")
	data := &ExportData{Skills: map[string][]registry.ItemDetail{
		"global": {{Name: "deep-skill", SourceURL: repo}},
	}}
	if err := performImport(data); err != nil {
		t.Fatalf("legacy import failed: %v", err)
	}

	reg := registry.New(RegistryDir)
	dir, _ := reg.FindSkillDir("deep-skill")
	if dir == "" {
		t.Fatal("legacy export entry was not imported")
	}
	if other, _ := reg.FindSkillDir("root-skill"); other != "" {
		t.Fatalf("legacy import pulled in the whole repo: %s", other)
	}
	read := reg.ReadOrigin(dir)
	if read.Origin.SubPath != "skills/deep-skill" {
		t.Fatalf("recovered sub_path = %q, want skills/deep-skill", read.Origin.SubPath)
	}
}

// TestImportMissingLocalSourceReportsSync 确认本地快照来源在本机不存在时给出
// 明确的离线搬运指引，而不是静默跳过。
func TestImportMissingLocalSourceReportsSync(t *testing.T) {
	isolateExportImportEnv(t)
	importMerge, importReplace = true, false

	gone := filepath.Join(t.TempDir(), "gone", "demo")
	data := &ExportData{Skills: map[string][]registry.ItemDetail{
		"global": {{Name: "demo", SourceURL: gone}},
	}}
	err := performImport(data)
	if err == nil {
		t.Fatal("import must fail when the local source is gone")
	}
	if !strings.Contains(err.Error(), "sm sync") {
		t.Fatalf("error should point at `sm sync`, got: %v", err)
	}
	if dir, _ := registry.New(RegistryDir).FindSkillDir("demo"); dir != "" {
		t.Fatal("a skill was written even though import failed")
	}
}
