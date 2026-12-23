package backup

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func BenchmarkBackupAndRestore(b *testing.B) {
	root := b.TempDir()
	dataDir := filepath.Join(root, "data")
	registryDir := filepath.Join(root, "registry")
	profilesDir := filepath.Join(root, "profiles")
	for _, dir := range []string{dataDir, registryDir, profilesDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			b.Fatal(err)
		}
	}
	for i := 0; i < 64; i++ {
		path := filepath.Join(registryDir, "skills", "global", fmt.Sprintf("skill-%03d", i), "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			b.Fatal(err)
		}
		body := make([]byte, 16<<10)
		fillPseudoRandom(body, uint64(i)+1)
		if err := os.WriteFile(path, body, 0644); err != nil {
			b.Fatal(err)
		}
	}
	m := New(dataDir, registryDir, profilesDir)
	archive, err := m.Backup("bench-source")
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		name := fmt.Sprintf("bench-%d", i)
		if _, err := m.Backup(name); err != nil {
			b.Fatal(err)
		}
		if err := m.Restore(archive); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	_ = filepath.Walk(dataDir+"/backups", func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			_ = os.Remove(path)
		}
		return nil
	})
}
