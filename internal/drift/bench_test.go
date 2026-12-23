package drift

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/woyin/skills-manager/internal/lockfile"
	"github.com/woyin/skills-manager/internal/tool"
)

func BenchmarkInspectMultiSkill(b *testing.B) {
	const (
		skillCount    = 20
		filesPerSkill = 10
	)
	project := b.TempDir()
	root := tool.GetProjectSkillDir(tool.Claude, project)
	regDir := b.TempDir()
	dbPath := filepath.Join(project, "absent.db")
	payload := make([]byte, 1024)
	for i := range payload {
		payload[i] = byte('a' + i%26)
	}

	entries := make(map[string]*lockfile.SkillEntry, skillCount)
	for i := 0; i < skillCount; i++ {
		name := fmt.Sprintf("skill-%02d", i)
		dest := filepath.Join(root, name)
		if err := os.MkdirAll(dest, 0o755); err != nil {
			b.Fatal(err)
		}
		for j := 0; j < filesPerSkill; j++ {
			file := "SKILL.md"
			if j > 0 {
				file = fmt.Sprintf("file-%02d.txt", j)
			}
			data := append([]byte(fmt.Sprintf("# skill %d file %d\n", i, j)), payload...)
			if err := os.WriteFile(filepath.Join(dest, file), data, 0o644); err != nil {
				b.Fatal(err)
			}
		}
		h, err := lockfile.ComputeHash(dest)
		if err != nil {
			b.Fatal(err)
		}
		entries[name] = &lockfile.SkillEntry{ComputedHash: h, Source: "https://example.com/" + name, Ref: "v1"}
	}
	if err := lockfile.NewManager(project).UpsertMany(entries); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		report, err := Inspect(b.Context(), project, project, dbPath, regDir)
		if err != nil {
			b.Fatal(err)
		}
		if len(report.Skills) != skillCount {
			b.Fatalf("inspected %d skills, want %d", len(report.Skills), skillCount)
		}
	}
}
