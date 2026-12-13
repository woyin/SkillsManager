package history

import (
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
