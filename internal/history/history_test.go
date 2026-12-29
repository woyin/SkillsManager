package history

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestHistoryIntegrity(t *testing.T) {
	dir, src := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("first"), 0644); err != nil {
		t.Fatal(err)
	}
	id, err := Save(dir, "demo", src)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := List(dir, "demo")
	if err != nil || len(entries) != 1 || entries[0].ID != id {
		t.Fatal(entries, err)
	}
	p, err := Resolve(dir, "demo", id)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(p, "SKILL.md"), []byte("second"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = Resolve(dir, "demo", id); err == nil {
		t.Fatal("tampered snapshot")
	}
	if _, err = Resolve(dir, "demo", ".."); err == nil {
		t.Fatal("invalid id")
	}
}

func BenchmarkHistorySave(b *testing.B) {
	data, src := b.TempDir(), b.TempDir()
	payload := bytes.Repeat([]byte("x"), 4<<10)
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), payload, 0600); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		name := fmt.Sprintf("bench-%d", i)
		if _, err := Save(data, name, src); err != nil {
			b.Fatal(err)
		}
	}
}
