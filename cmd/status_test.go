package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woyin/skills-manager/internal/tool"
)

func TestFormatTokenCount(t *testing.T) {
	tests := []struct {
		name   string
		input  int64
		expect string
	}{
		{"zero", 0, "0"},
		{"small", 42, "42"},
		{"thousands", 1500, "1.5K"},
		{"millions", 2500000, "2.5M"},
		{"billions", 3000000000, "3.0B"},
		{"exact thousand", 1000, "1.0K"},
		{"exact million", 1000000, "1.0M"},
		{"exact billion", 1000000000, "1.0B"},
		{"under thousand", 999, "999"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := formatTokenCount(tt.input)
			if result != tt.expect {
				t.Errorf("formatTokenCount(%d) = %q, want %q", tt.input, result, tt.expect)
			}
		})
	}
}

func TestWriteProjectStatusShowsProjectInstallAndOrphan(t *testing.T) {
	// 快照先于任何赋值；随后固定 Agent 集与 PATH（宿主工具二进制不可见）。
	isolateCmdGlobals(t)
	isolateAgents(t, "claude")
	isolatePath(t)
	isolateEnv(t)

	RegistryDir = filepath.Join(t.TempDir(), "registry")
	if err := os.MkdirAll(filepath.Join(RegistryDir, "skills", "global", "orphan"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RegistryDir, "skills", "global", "orphan", "SKILL.md"),
		[]byte("---\nname: orphan\ndescription: long enough description here\n---\n# o\n"), 0644); err != nil {
		t.Fatal(err)
	}

	projectDir := t.TempDir()
	linkDir := filepath.Join(projectDir, tool.Claude.ProjectSkillDir)
	if err := os.MkdirAll(linkDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(RegistryDir, "skills", "global", "orphan"), filepath.Join(linkDir, "orphan")); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := writeProjectStatus(&buf, projectDir); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "orphan") {
		t.Fatalf("expected orphan in status:\n%s", out)
	}
	if !strings.Contains(out, "Issues:") {
		t.Fatalf("expected Issues section:\n%s", out)
	}
	if !strings.Contains(out, "INSTALLED (project)") {
		t.Fatalf("expected project section:\n%s", out)
	}
}

func TestWriteProjectStatusReportsBrokenSymlink(t *testing.T) {
	isolateCmdGlobals(t)
	isolateAgents(t, "claude")
	isolatePath(t)
	isolateEnv(t)

	projectDir := t.TempDir()
	linkDir := filepath.Join(projectDir, tool.Claude.ProjectSkillDir)
	if err := os.MkdirAll(linkDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing-target"), filepath.Join(linkDir, "gone")); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := writeProjectStatus(&buf, projectDir); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "broken") || !strings.Contains(out, "gone") {
		t.Fatalf("expected broken issue:\n%s", out)
	}
}

// TestStatusCollectorRegistryIndexDedupesOrphanAcrossCopies 验证懒加载的
// registry name->path 索引与 orphanChecked 缓存：同一 orphan 技能名在两个
// agent 目录下各有一份 copy 安装时，只报一条 orphan，且未注册的技能不报。
func TestStatusCollectorRegistryIndexDedupesOrphanAcrossCopies(t *testing.T) {
	isolateCmdGlobals(t)
	isolatePath(t)
	isolateEnv(t)

	RegistryDir = filepath.Join(t.TempDir(), "registry")
	orphanDir := filepath.Join(RegistryDir, "skills", "global", "orphan")
	if err := os.MkdirAll(orphanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphanDir, "SKILL.md"),
		[]byte("---\nname: orphan\ndescription: long enough description here\n---\n# o\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	c := newStatusCollector()
	if c.regIndexLoaded {
		t.Fatal("registry index must be loaded lazily, not eagerly")
	}

	root := t.TempDir()
	for _, agent := range []string{"claude", "codex"} {
		dir := filepath.Join(root, agent, "skills")
		if err := os.MkdirAll(filepath.Join(dir, "orphan"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "unregistered"), 0o755); err != nil {
			t.Fatal(err)
		}
		c.scan(tool.Claude, "project", dir)
	}

	if !c.regIndexLoaded {
		t.Fatal("registry index should be loaded after scanning a copy entry")
	}
	if got := len(c.project); got != 4 {
		t.Fatalf("project entries = %d, want 4", got)
	}
	orphans := 0
	for _, iss := range c.issues {
		if iss.Kind == "orphan" {
			orphans++
			if iss.Name != "orphan" {
				t.Fatalf("unexpected orphan name %q", iss.Name)
			}
			if iss.Path != orphanDir {
				t.Fatalf("orphan path = %q, want %q", iss.Path, orphanDir)
			}
		}
	}
	if orphans != 1 {
		t.Fatalf("orphan issues = %d, want 1 (issues=%+v)", orphans, c.issues)
	}
	for _, e := range c.project {
		if e.Kind != "copy" {
			t.Fatalf("copy entry %q kind = %q, want copy", e.Name, e.Kind)
		}
	}
}

// TestStatusCollectorCachesSymlinkOrphanTarget 验证两个 symlink 指向同一
// orphan registry 原件时只报一条 orphan，且 orphanTargetChecked 生效。
func TestStatusCollectorCachesSymlinkOrphanTarget(t *testing.T) {
	isolateCmdGlobals(t)
	isolatePath(t)
	isolateEnv(t)

	RegistryDir = filepath.Join(t.TempDir(), "registry")
	orphanDir := filepath.Join(RegistryDir, "skills", "global", "linked")
	if err := os.MkdirAll(orphanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphanDir, "SKILL.md"),
		[]byte("---\nname: linked\ndescription: long enough description here\n---\n# l\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	c := newStatusCollector()
	for _, agent := range []string{"a", "b"} {
		dir := filepath.Join(root, agent)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(orphanDir, filepath.Join(dir, "linked")); err != nil {
			t.Fatal(err)
		}
		c.scan(tool.Claude, "project", dir)
	}

	if len(c.orphanTargetChecked) != 1 {
		t.Fatalf("orphanTargetChecked = %v, want 1 cached target", c.orphanTargetChecked)
	}
	orphans := 0
	for _, iss := range c.issues {
		if iss.Kind == "orphan" {
			orphans++
		}
	}
	if orphans != 1 {
		t.Fatalf("orphan issues = %d, want 1 (issues=%+v)", orphans, c.issues)
	}
	if len(c.project) != 2 {
		t.Fatalf("project entries = %d, want 2", len(c.project))
	}
	for _, e := range c.project {
		if e.Kind != "symlink" {
			t.Fatalf("entry %q kind = %q, want symlink", e.Path, e.Kind)
		}
	}
}

// BenchmarkStatusCollectorScan 基准：单次 status 扫描（含 symlink/copy/orphan
// 判定与 registry 索引懒加载）。
func BenchmarkStatusCollectorScan(b *testing.B) {
	prevRegistry := RegistryDir
	b.Cleanup(func() { RegistryDir = prevRegistry })
	prevHome, hadHome := os.LookupEnv("HOME")
	b.Cleanup(func() {
		if hadHome {
			_ = os.Setenv("HOME", prevHome)
		} else {
			_ = os.Unsetenv("HOME")
		}
	})

	RegistryDir = filepath.Join(b.TempDir(), "registry")
	orphanDir := filepath.Join(RegistryDir, "skills", "global", "orphan")
	if err := os.MkdirAll(orphanDir, 0o755); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphanDir, "SKILL.md"), []byte("---\nname: orphan\n---\n"), 0o644); err != nil {
		b.Fatal(err)
	}
	normalDir := filepath.Join(RegistryDir, "skills", "global", "normal")
	if err := os.MkdirAll(filepath.Join(normalDir, ".git"), 0o755); err != nil {
		b.Fatal(err)
	}

	scanDirs := make([]string, 0, 8)
	for i := 0; i < 8; i++ {
		dir := filepath.Join(b.TempDir(), "skills")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.Symlink(orphanDir, filepath.Join(dir, "orphan")); err != nil {
			b.Fatal(err)
		}
		if err := os.Symlink(normalDir, filepath.Join(dir, "normal")); err != nil {
			b.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "copy-normal"), 0o755); err != nil {
			b.Fatal(err)
		}
		scanDirs = append(scanDirs, dir)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c := newStatusCollector()
		for _, d := range scanDirs {
			c.scan(tool.Claude, "project", d)
		}
	}
}
