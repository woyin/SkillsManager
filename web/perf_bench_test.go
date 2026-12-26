package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/woyin/skills-manager/internal/profile"
	"github.com/woyin/skills-manager/internal/registry"
)

// seedBenchRegistry 在 regDir 下创建 50 个技能（5 个分类）与 1 个 MCP 定义，
// 返回 regDir。三个基准共用同一数据集，便于横向比较。
func seedBenchRegistry(b *testing.B) string {
	b.Helper()
	regDir := filepath.Join(b.TempDir(), "registry")
	for i := 0; i < 50; i++ {
		cat := fmt.Sprintf("cat-%d", i%5)
		name := fmt.Sprintf("skill-%02d", i)
		skillDir := filepath.Join(regDir, "skills", cat, name)
		if err := os.MkdirAll(skillDir, 0755); err != nil {
			b.Fatal(err)
		}
		content := fmt.Sprintf("---\nname: %s\ndescription: A well-formed benchmark skill description for %s\n---\n\n## Overview\n\nBody text.\n\n## Usage\n\nMore text.\n\n## Notes\n\nFinal notes.\n", name, name)
		if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(content), 0644); err != nil {
			b.Fatal(err)
		}
	}
	mcpDir := filepath.Join(regDir, "mcp")
	if err := os.MkdirAll(mcpDir, 0755); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mcpDir, "github.json"), []byte(`{"mcpServers":{"github":{"type":"stdio","command":"github"}}}`), 0644); err != nil {
		b.Fatal(err)
	}
	return regDir
}

func BenchmarkHandleRegistry50Skills(b *testing.B) {
	regDir := seedBenchRegistry(b)
	h := NewHandler(registry.New(regDir), nil)
	req := httptest.NewRequest(http.MethodGet, "/api/registry", nil)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		h.handleRegistry(w, req)
	}
}

// BenchmarkHandleSkill50Skills 测量 D4 后单技能详情查询的代价：
// 应只做 O(C) 目录定位 + 1 次 SKILL.md 读 + 1 次 origin 读 + 1 次 Stat，
// 而非全表扫描 50 个技能。
func BenchmarkHandleSkill50Skills(b *testing.B) {
	regDir := seedBenchRegistry(b)
	h := NewHandler(registry.New(regDir), nil)
	req := httptest.NewRequest(http.MethodGet, "/api/skill?name=skill-25&category=cat-0", nil)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		h.handleSkill(w, req)
		if w.Code != http.StatusOK {
			b.Fatalf("status = %d, want 200 (%s)", w.Code, w.Body.String())
		}
	}
}

// BenchmarkHandleProfiles 测量 D5 后 /api/profiles 的代价：
// Registry 只扫描一次（ListSkills + ListMCP），成员校验走内存索引，
// 不再随 Profile×成员 数量增长。
func BenchmarkHandleProfiles(b *testing.B) {
	regDir := seedBenchRegistry(b)
	profilesDir := filepath.Join(b.TempDir(), "profiles")
	loader := profile.NewLoader(profilesDir)
	for i := 0; i < 5; i++ {
		members := make([]string, 0, 10)
		for j := 0; j < 10; j++ {
			members = append(members, fmt.Sprintf("skill-%02d", i*10+j))
		}
		if err := loader.Save(fmt.Sprintf("prof-%d", i), &profile.Profile{
			Skills: members,
			MCP:    []string{"github"},
		}); err != nil {
			b.Fatal(err)
		}
	}
	h := NewHandler(registry.New(regDir), nil).WithProfilesDir(profilesDir)
	req := httptest.NewRequest(http.MethodGet, "/api/profiles", nil)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		h.handleProfiles(w, req)
		if w.Code != http.StatusOK {
			b.Fatalf("status = %d, want 200 (%s)", w.Code, w.Body.String())
		}
	}
}
