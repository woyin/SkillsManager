package cmd

import (
	"testing"

	"github.com/woyin/skills-manager/internal/registry"
	"github.com/woyin/skills-manager/internal/tool"
)

// setFlag 返回一个仅置位指定标志的 specialFlags，用于隔离测试单个标志的解析。
func setFlag(flag string) *specialFlags {
	f := newSpecialFlags()
	if flag == "global" {
		f.global = true
		return f
	}
	if b, ok := f.vals[flag]; ok {
		*b = true
	}
	return f
}

func TestSpecialFlagsResolve(t *testing.T) {
	tests := []struct {
		name   string
		flag   string
		expect string
	}{
		{"global", "global", registry.Global},
		{"codex", "codex", registry.CodexOnly},
		{"claude", "claude", registry.ClaudeOnly},
		{"gemini", "gemini", registry.GeminiOnly},
		{"opencode", "opencode", registry.OpenCodeOnly},
		{"hermes", "hermes", registry.HermesOnly},
		{"openclaw", "openclaw", registry.OpenClawOnly},
		{"none", "", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := setFlag(tt.flag).Resolve()
			if result != tt.expect {
				t.Errorf("Resolve() = %q, want %q", result, tt.expect)
			}
		})
	}
}

func TestSpecialDirectoryCatalogAgreement(t *testing.T) {
	seen := make(map[string]string)
	for _, spec := range tool.SpecialFlagSpecs() {
		if spec.SpecialDir == registry.Global || !registry.IsSpecialDir(spec.SpecialDir) {
			t.Errorf("agent %q has invalid special directory %q", spec.Flag, spec.SpecialDir)
		}
		if previous, exists := seen[spec.SpecialDir]; exists {
			t.Errorf("agents %q and %q share special directory %q", previous, spec.Flag, spec.SpecialDir)
		}
		seen[spec.SpecialDir] = spec.Flag
		if got := tool.NameForSpecialDir(spec.SpecialDir); got != spec.Flag {
			t.Errorf("NameForSpecialDir(%q) = %q, want %q", spec.SpecialDir, got, spec.Flag)
		}
	}
}

func TestSpecialFlagsResolvePriority(t *testing.T) {
	// Global takes precedence over single-tool flags.
	f := newSpecialFlags()
	f.global = true
	*f.vals["codex"] = true
	*f.vals["claude"] = true
	result := f.Resolve()
	if result != registry.Global {
		t.Errorf("Expected Global to take priority, got %q", result)
	}
}
