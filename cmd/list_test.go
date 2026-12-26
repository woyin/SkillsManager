package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woyin/skills-manager/internal/registry"
	"github.com/woyin/skills-manager/internal/tool"
)

func TestWriteRegistryListCanFilterSkillsOnly(t *testing.T) {
	reg := setupListRegistry(t)
	var out bytes.Buffer

	if err := writeRegistryList(&out, reg, true, false); err != nil {
		t.Fatalf("writeRegistryList failed: %v", err)
	}

	text := out.String()
	if !strings.Contains(text, "SKILLS:") {
		t.Fatalf("Expected skills section, got:\n%s", text)
	}
	if strings.Contains(text, "MCP:") {
		t.Fatalf("Did not expect MCP section, got:\n%s", text)
	}
	if !strings.Contains(text, "cloudflare") || !strings.Contains(text, "global") {
		t.Fatalf("Expected skill categories, got:\n%s", text)
	}
}

func TestWriteRegistryListCanFilterMCPOnly(t *testing.T) {
	reg := setupListRegistry(t)
	var out bytes.Buffer

	if err := writeRegistryList(&out, reg, false, true); err != nil {
		t.Fatalf("writeRegistryList failed: %v", err)
	}

	text := out.String()
	if strings.Contains(text, "SKILLS:") {
		t.Fatalf("Did not expect skills section, got:\n%s", text)
	}
	if !strings.Contains(text, "MCP:") {
		t.Fatalf("Expected MCP section, got:\n%s", text)
	}
	if !strings.Contains(text, "github") {
		t.Fatalf("Expected MCP entry, got:\n%s", text)
	}
	// 新增 transport 列：github server 走 stdio（command 字段存在）。
	if !strings.Contains(text, "stdio") {
		t.Fatalf("Expected stdio transport, got:\n%s", text)
	}
}

func TestWriteRegistryListGlobalOnly(t *testing.T) {
	setupListGlobals(t)
	listGlobal = true

	var out bytes.Buffer
	if err := writeRegistryList(&out, setupListRegistry(t), true, false); err != nil {
		t.Fatalf("writeRegistryList failed: %v", err)
	}

	text := out.String()
	if !strings.Contains(text, "base-skill") || !strings.Contains(text, "global") {
		t.Fatalf("expected global skill, got:\n%s", text)
	}
	if strings.Contains(text, "worker-skill") || strings.Contains(text, "cloudflare") {
		t.Fatalf("did not expect non-global skill, got:\n%s", text)
	}
}

func setupListRegistry(t *testing.T) *registry.Registry {
	t.Helper()

	dir := t.TempDir()
	for _, path := range []string{
		filepath.Join(dir, "skills", "global", "base-skill"),
		filepath.Join(dir, "skills", "cloudflare", "worker-skill"),
		filepath.Join(dir, "mcp"),
	} {
		if err := os.MkdirAll(path, 0755); err != nil {
			t.Fatalf("creating registry path: %v", err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "mcp", "github.json"),
		[]byte(`{"mcpServers":{"github":{"command":"github-mcp","url":"https://api.github.com/mcp"}}}`), 0644); err != nil {
		t.Fatalf("writing mcp: %v", err)
	}

	return registry.New(dir)
}

func TestWriteRegistryListJSONIncludesSkillsAndMCP(t *testing.T) {
	var out bytes.Buffer
	if err := writeRegistryListJSON(&out, setupListRegistry(t), false, false); err != nil {
		t.Fatalf("writeRegistryListJSON failed: %v", err)
	}

	var inventory struct {
		Skills []registrySkillJSON `json:"skills"`
		MCP    []registryMCPJSON   `json:"mcp"`
	}
	if err := json.Unmarshal(out.Bytes(), &inventory); err != nil {
		t.Fatalf("invalid Registry JSON %q: %v", out.String(), err)
	}
	if len(inventory.Skills) != 2 || inventory.Skills[0].Name != "worker-skill" || inventory.Skills[0].Category != "cloudflare" {
		t.Fatalf("skills JSON = %#v", inventory.Skills)
	}
	if inventory.Skills[1].Name != "base-skill" || inventory.Skills[1].Category != "global" {
		t.Fatalf("skills JSON = %#v", inventory.Skills)
	}
	if len(inventory.MCP) != 1 || inventory.MCP[0].Name != "github" || inventory.MCP[0].Path == "" {
		t.Fatalf("MCP JSON = %#v", inventory.MCP)
	}
}

func TestWriteRegistryListJSONHonorsSkillsAndMCPFilters(t *testing.T) {
	reg := setupListRegistry(t)

	var skillsOut bytes.Buffer
	if err := writeRegistryListJSON(&skillsOut, reg, true, false); err != nil {
		t.Fatalf("skills-only JSON failed: %v", err)
	}
	var skillsOnly struct {
		Skills []registrySkillJSON `json:"skills"`
		MCP    []registryMCPJSON   `json:"mcp"`
	}
	if err := json.Unmarshal(skillsOut.Bytes(), &skillsOnly); err != nil {
		t.Fatalf("invalid skills-only JSON: %v", err)
	}
	if len(skillsOnly.Skills) != 2 || len(skillsOnly.MCP) != 0 {
		t.Fatalf("skills-only JSON = %#v / %#v", skillsOnly.Skills, skillsOnly.MCP)
	}

	var mcpOut bytes.Buffer
	if err := writeRegistryListJSON(&mcpOut, reg, false, true); err != nil {
		t.Fatalf("MCP-only JSON failed: %v", err)
	}
	var mcpOnly struct {
		Skills []registrySkillJSON `json:"skills"`
		MCP    []registryMCPJSON   `json:"mcp"`
	}
	if err := json.Unmarshal(mcpOut.Bytes(), &mcpOnly); err != nil {
		t.Fatalf("invalid MCP-only JSON: %v", err)
	}
	if len(mcpOnly.Skills) != 0 || len(mcpOnly.MCP) != 1 {
		t.Fatalf("MCP-only JSON = %#v / %#v", mcpOnly.Skills, mcpOnly.MCP)
	}
}

func TestWriteRegistryListJSONGlobalOnly(t *testing.T) {
	setupListGlobals(t)
	listGlobal = true

	var out bytes.Buffer
	if err := writeRegistryListJSON(&out, setupListRegistry(t), true, false); err != nil {
		t.Fatalf("writeRegistryListJSON failed: %v", err)
	}

	var inventory struct {
		Skills []registrySkillJSON `json:"skills"`
	}
	if err := json.Unmarshal(out.Bytes(), &inventory); err != nil {
		t.Fatalf("invalid Registry JSON %q: %v", out.String(), err)
	}
	if len(inventory.Skills) != 1 || inventory.Skills[0].Name != "base-skill" || inventory.Skills[0].Category != registry.Global {
		t.Fatalf("global-only skills JSON = %#v", inventory.Skills)
	}
}

// TestScanSkillDirClassifiesTypesFromDirEntry 验证 scanSkillDir 在复用
// DirEntry.Type() 后仍正确区分 symlink/dir、跳过 .gitkeep，并按名排序。
func TestScanSkillDirClassifiesTypesFromDirEntry(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "skills")
	if err := os.MkdirAll(filepath.Join(dir, "real-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitkeep"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plain-file"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := scanSkillDir(dir)
	want := []scannedEntry{
		{name: "linked", typ: "symlink"},
		{name: "plain-file", typ: "dir"},
		{name: "real-dir", typ: "dir"},
	}
	if len(got) != len(want) {
		t.Fatalf("scanSkillDir = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("scanSkillDir[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestScanSkillDirMissingDirReturnsNil 验证目录不可读时仍返回 nil。
func TestScanSkillDirMissingDirReturnsNil(t *testing.T) {
	if got := scanSkillDir(filepath.Join(t.TempDir(), "does-not-exist")); got != nil {
		t.Fatalf("scanSkillDir(missing) = %+v, want nil", got)
	}
}

// BenchmarkScanSkillDir 基准：单次 --installed 目录扫描。
func BenchmarkScanSkillDir(b *testing.B) {
	root := b.TempDir()
	dir := filepath.Join(root, "skills")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		b.Fatal(err)
	}
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		b.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		name := fmt.Sprintf("skill-%02d", i)
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			b.Fatal(err)
		}
		linkName := fmt.Sprintf("link-%02d", i)
		if err := os.Symlink(target, filepath.Join(dir, linkName)); err != nil {
			b.Fatal(err)
		}
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if entries := scanSkillDir(dir); len(entries) != 40 {
			b.Fatalf("entries = %d, want 40", len(entries))
		}
	}
}

// setupListGlobals 还原 list 的包级 flag，避免测试间污染。
func setupListGlobals(t *testing.T) {
	t.Helper()
	oldAgents, oldProject, oldDir, oldGlobal := listAgents, listProject, listDir, listGlobal
	t.Cleanup(func() {
		listAgents, listProject, listDir, listGlobal = oldAgents, oldProject, oldDir, oldGlobal
	})
}

// TestListDefaultShowsRegistry verifies that the bare default lists the
// Registry inventory (ADR 0015), not Installed Skills.
func TestListDefaultShowsRegistry(t *testing.T) {
	isolateCmdGlobals(t)
	setTestHome(t, t.TempDir())
	RegistryDir = filepath.Join(t.TempDir(), "registry")
	makeRegistrySkill(t, RegistryDir, "global", "reg-skill")

	var out, stderr bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&stderr)
	rootCmd.SetArgs([]string{"list"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatal(err)
	}
	inventory := out.String()
	if !strings.Contains(inventory, "reg-skill") || stderr.Len() != 0 {
		t.Fatalf("bare list: stdout=%q stderr=%q", inventory, stderr.String())
	}

	out.Reset()
	rootCmd.SetArgs([]string{"list", "--registry", RegistryDir})
	if err := rootCmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if out.String() != inventory || stderr.Len() != 0 {
		t.Fatalf("registry path: stdout=%q stderr=%q", out.String(), stderr.String())
	}
}

// TestListByAgentGlobalScansHomeDir 验证默认（--project=false）扫全局目录。
func TestListByAgentGlobalScansHomeDir(t *testing.T) {
	setupListGlobals(t)
	tmpHome := t.TempDir()
	setTestHome(t, tmpHome)

	registry := filepath.Join(t.TempDir(), "registry")
	oldRegistry := RegistryDir
	RegistryDir = registry
	t.Cleanup(func() { RegistryDir = oldRegistry })

	skill := makeRegistrySkill(t, registry, "global", "gskill")
	makeLink(t, filepath.Join(tmpHome, tool.Claude.SkillDir, "gskill"), skill)

	listAgents = []string{"claude"}
	listProject = false
	var out bytes.Buffer
	if err := listByAgent(&out); err != nil {
		t.Fatalf("listByAgent: %v", err)
	}
	if !bytes.Contains(out.Bytes(), []byte("gskill")) {
		t.Fatalf("expected gskill in output, got: %s", out.String())
	}
}

// TestListByAgentProjectScansProjectDir 验证 --project 扫项目级目录。
func TestListByAgentProjectScansProjectDir(t *testing.T) {
	setupListGlobals(t)
	setTestHome(t, t.TempDir())
	projectDir := t.TempDir()

	registry := filepath.Join(t.TempDir(), "registry")
	oldRegistry := RegistryDir
	RegistryDir = registry
	t.Cleanup(func() { RegistryDir = oldRegistry })

	skill := makeRegistrySkill(t, registry, "global", "pskill")
	// 仅在项目级放链接，全局不放
	makeLink(t, filepath.Join(projectDir, tool.Claude.ProjectSkillDir, "pskill"), skill)

	listAgents = []string{"claude"}
	listProject = true
	listDir = projectDir
	var out bytes.Buffer
	if err := listByAgent(&out); err != nil {
		t.Fatalf("listByAgent: %v", err)
	}
	if !bytes.Contains(out.Bytes(), []byte("pskill")) {
		t.Fatalf("expected pskill in project output, got: %s", out.String())
	}
}

// TestListInstalledShowsEveSubagent verifies that listInstalled surfaces
// skills installed into an Eve subagent directory (agent/subagents/<n>/skills),
// which is outside the per-tool skill-dir scan. Mirrors npx skills, which
// scans getEveSubagentSkillsDir for every subagent.
func TestListInstalledShowsEveSubagent(t *testing.T) {
	setupListGlobals(t)
	tmpHome := t.TempDir()
	setTestHome(t, tmpHome)

	regDir := filepath.Join(t.TempDir(), "registry")
	oldRegistry := RegistryDir
	RegistryDir = regDir
	t.Cleanup(func() { RegistryDir = oldRegistry })

	projectDir := t.TempDir()
	skill := makeRegistrySkill(t, regDir, "global", "esub")
	// Place a symlink in an Eve subagent skills dir.
	makeLink(t, filepath.Join(projectDir, "agent", "subagents", "researcher", "skills", "esub"), skill)

	listAgents = nil
	listProject = true
	listGlobal = false
	listDir = projectDir
	var out bytes.Buffer
	if err := printInstalledSkills(&out); err != nil {
		t.Fatalf("printInstalledSkills: %v", err)
	}
	if !strings.Contains(out.String(), "esub") {
		t.Fatalf("expected Eve subagent skill 'esub' in output, got: %s", out.String())
	}
	if !strings.Contains(out.String(), "eve:researcher") {
		t.Fatalf("expected 'eve:researcher' label in output, got: %s", out.String())
	}
}

// TestListInstalledJSONShowsEveSubagent verifies JSON output includes Eve
// subagent installs with the subagent in the agents list.
func TestListInstalledJSONShowsEveSubagent(t *testing.T) {
	setupListGlobals(t)
	tmpHome := t.TempDir()
	setTestHome(t, tmpHome)

	regDir := filepath.Join(t.TempDir(), "registry")
	oldRegistry := RegistryDir
	RegistryDir = regDir
	t.Cleanup(func() { RegistryDir = oldRegistry })

	projectDir := t.TempDir()
	skill := makeRegistrySkill(t, regDir, "global", "esubjson")
	makeLink(t, filepath.Join(projectDir, "agent", "subagents", "writer", "skills", "esubjson"), skill)

	listAgents = nil
	listProject = true
	listGlobal = false
	listDir = projectDir
	var out bytes.Buffer
	if err := listInstalledJSON(&out); err != nil {
		t.Fatalf("listInstalledJSON: %v", err)
	}
	body := out.String()
	if !strings.Contains(body, "esubjson") {
		t.Fatalf("expected 'esubjson' in JSON output, got: %s", body)
	}
	if !strings.Contains(body, "eve:writer") {
		t.Fatalf("expected 'eve:writer' in JSON agents, got: %s", body)
	}
}
