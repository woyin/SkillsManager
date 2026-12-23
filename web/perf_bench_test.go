package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/woyin/skills-manager/internal/registry"
)

func BenchmarkHandleRegistry50Skills(b *testing.B) {
	dir := b.TempDir()
	regDir := filepath.Join(dir, "registry")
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
	h := NewHandler(registry.New(regDir), nil)
	req := httptest.NewRequest(http.MethodGet, "/api/registry", nil)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		h.handleRegistry(w, req)
	}
}
