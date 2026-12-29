package lockfile

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestManagerLoadMissing verifies Load returns an empty lock when the file doesn't exist.
func TestManagerLoadMissing(t *testing.T) {
	dir := t.TempDir()
	lm := NewManager(dir)

	lock, err := lm.Load()
	if err != nil {
		t.Fatalf("Load on missing file: %v", err)
	}
	if lock.Version != currentVersion {
		t.Errorf("version = %d, want %d", lock.Version, currentVersion)
	}
	if len(lock.Skills) != 0 {
		t.Errorf("expected empty skills map, got %d entries", len(lock.Skills))
	}
}

// TestManagerSaveLoadRoundTrip verifies Save then Load preserves entries.
func TestManagerSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	lm := NewManager(dir)

	lock := &LocalLock{
		Version: currentVersion,
		Skills: map[string]*SkillEntry{
			"my-skill": {
				Source:       "owner/repo",
				SourceType:   "github",
				SourceURL:    "https://github.com/owner/repo",
				SkillPath:    "skills/my-skill/SKILL.md",
				ComputedHash: "abc123",
			},
		},
	}

	if err := lm.Save(lock); err != nil {
		t.Fatalf("Save: %v", err)
	}

	loaded, err := lm.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	entry, ok := loaded.Skills["my-skill"]
	if !ok {
		t.Fatal("my-skill not found in loaded lock")
	}
	if entry.Source != "owner/repo" {
		t.Errorf("Source = %q, want %q", entry.Source, "owner/repo")
	}
	if entry.ComputedHash != "abc123" {
		t.Errorf("ComputedHash = %q, want %q", entry.ComputedHash, "abc123")
	}
}

// TestManagerUpsert verifies Upsert adds and updates entries.
func TestManagerUpsert(t *testing.T) {
	dir := t.TempDir()
	lm := NewManager(dir)

	err := lm.Upsert("skill-a", &SkillEntry{Source: "owner/repo", SourceType: "github"})
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	lock, _ := lm.Load()
	if len(lock.Skills) != 1 {
		t.Fatalf("expected 1 skill, got %d", len(lock.Skills))
	}

	// Update existing entry
	err = lm.Upsert("skill-a", &SkillEntry{Source: "owner/repo2", SourceType: "github"})
	if err != nil {
		t.Fatalf("Upsert update: %v", err)
	}

	lock, _ = lm.Load()
	if lock.Skills["skill-a"].Source != "owner/repo2" {
		t.Errorf("Source = %q, want %q", lock.Skills["skill-a"].Source, "owner/repo2")
	}
}

// TestManagerRemove verifies Remove deletes entries.
func TestManagerRemove(t *testing.T) {
	dir := t.TempDir()
	lm := NewManager(dir)

	lm.Upsert("skill-a", &SkillEntry{Source: "owner/repo"})
	lm.Upsert("skill-b", &SkillEntry{Source: "owner/repo"})

	err := lm.Remove("skill-a")
	if err != nil {
		t.Fatalf("Remove: %v", err)
	}

	lock, _ := lm.Load()
	if _, ok := lock.Skills["skill-a"]; ok {
		t.Error("skill-a should have been removed")
	}
	if _, ok := lock.Skills["skill-b"]; !ok {
		t.Error("skill-b should still exist")
	}
}

// TestManagerExists verifies Exists reports file presence.
func TestManagerExists(t *testing.T) {
	dir := t.TempDir()
	lm := NewManager(dir)

	if lm.Exists() {
		t.Error("Exists should be false before Save")
	}

	lm.Upsert("x", &SkillEntry{Source: "s"})

	if !lm.Exists() {
		t.Error("Exists should be true after Save")
	}
}

// TestSortedNames verifies skill names are returned sorted.
func TestSortedNames(t *testing.T) {
	lock := &LocalLock{
		Skills: map[string]*SkillEntry{
			"zebra":  {},
			"apple":  {},
			"monkey": {},
		},
	}
	names := lock.SortedNames()
	expected := []string{"apple", "monkey", "zebra"}
	if len(names) != len(expected) {
		t.Fatalf("got %d names, want %d", len(names), len(expected))
	}
	for i, want := range expected {
		if names[i] != want {
			t.Errorf("names[%d] = %q, want %q", i, names[i], want)
		}
	}
}

// TestComputeHash verifies hashing is stable and content-sensitive.
func TestComputeHash(t *testing.T) {
	dir := t.TempDir()

	// Create a skill directory
	skillDir := filepath.Join(dir, "my-skill")
	os.MkdirAll(skillDir, 0755)
	os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# My Skill"), 0644)
	os.WriteFile(filepath.Join(skillDir, "helper.md"), []byte("help"), 0644)

	hash1, err := ComputeHash(skillDir)
	if err != nil {
		t.Fatalf("ComputeHash: %v", err)
	}

	// Same content → same hash
	hash2, err := ComputeHash(skillDir)
	if err != nil {
		t.Fatalf("ComputeHash second: %v", err)
	}
	if hash1 != hash2 {
		t.Error("hash changed for identical content")
	}

	// Different content → different hash
	os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# Changed"), 0644)
	hash3, err := ComputeHash(skillDir)
	if err != nil {
		t.Fatalf("ComputeHash third: %v", err)
	}
	if hash1 == hash3 {
		t.Error("hash unchanged after content modification")
	}
}

// TestComputeHashSkipsGitDir verifies .git directory is excluded from hash.
func TestComputeHashSkipsGitDir(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "my-skill")
	os.MkdirAll(skillDir, 0755)
	os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# Skill"), 0644)

	hash1, _ := ComputeHash(skillDir)

	// Add a .git directory with content
	gitDir := filepath.Join(skillDir, ".git")
	os.MkdirAll(gitDir, 0755)
	os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/main"), 0644)

	hash2, _ := ComputeHash(skillDir)

	if hash1 != hash2 {
		t.Error("hash changed when .git content was added (should be skipped)")
	}
}

// TestManagerRemoveMany verifies RemoveMany deletes several entries in one
// load/write pass while leaving unrelated entries intact.
func TestManagerRemoveMany(t *testing.T) {
	dir := t.TempDir()
	lm := NewManager(dir)

	seed := &LocalLock{Version: currentVersion, Skills: map[string]*SkillEntry{
		"a":    {Source: "o/r", SourceType: "github", ComputedHash: "h1"},
		"b":    {Source: "o/r", SourceType: "github", ComputedHash: "h2"},
		"c":    {Source: "o/r", SourceType: "github", ComputedHash: "h3"},
		"keep": {Source: "o/r", SourceType: "github", ComputedHash: "h4"},
	}}
	if err := lm.Save(seed); err != nil {
		t.Fatal(err)
	}

	if err := lm.RemoveMany([]string{"a", "b", "c"}); err != nil {
		t.Fatalf("RemoveMany: %v", err)
	}
	got, err := lm.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b", "c"} {
		if _, ok := got.Skills[name]; ok {
			t.Errorf("%s should have been removed", name)
		}
	}
	if _, ok := got.Skills["keep"]; !ok {
		t.Error("keep should remain")
	}
	if got.Version != currentVersion {
		t.Errorf("version = %d, want %d", got.Version, currentVersion)
	}
}

// TestManagerRemoveManyNoChangeDoesNotWrite verifies that when none of the
// requested names exist, RemoveMany leaves the filesystem untouched (and does
// not create a lockfile that did not exist).
func TestManagerRemoveManyNoChangeDoesNotWrite(t *testing.T) {
	dir := t.TempDir()
	lm := NewManager(dir)

	if err := lm.RemoveMany([]string{"missing", "also-missing"}); err != nil {
		t.Fatalf("RemoveMany on missing file: %v", err)
	}
	if lm.Exists() {
		t.Error("RemoveMany must not create skills-lock.json when nothing changed")
	}

	if err := lm.Upsert("present", &SkillEntry{Source: "o/r"}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(lm.Path())
	if err != nil {
		t.Fatal(err)
	}
	if err := lm.RemoveMany([]string{"not-there"}); err != nil {
		t.Fatalf("RemoveMany no-op: %v", err)
	}
	after, err := os.ReadFile(lm.Path())
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Errorf("lockfile changed on no-op RemoveMany:\nbefore=%s\nafter=%s", before, after)
	}
}

// TestManagerRemoveManyEmptyList verifies an empty name list is a no-op.
func TestManagerRemoveManyEmptyList(t *testing.T) {
	dir := t.TempDir()
	lm := NewManager(dir)
	if err := lm.RemoveMany(nil); err != nil {
		t.Fatalf("RemoveMany(nil): %v", err)
	}
	if lm.Exists() {
		t.Error("RemoveMany(nil) must not create a lockfile")
	}
}

// BenchmarkRemoveMany measures one batched removal of 50 of 100 entries.
func BenchmarkRemoveMany(b *testing.B) {
	dir := b.TempDir()
	lm := NewManager(dir)
	seed := &LocalLock{Version: currentVersion, Skills: make(map[string]*SkillEntry, 100)}
	names := make([]string, 0, 50)
	for i := 0; i < 100; i++ {
		name := fmt.Sprintf("skill-%03d", i)
		seed.Skills[name] = &SkillEntry{Source: "o/r", SourceType: "github", ComputedHash: "h"}
		if i < 50 {
			names = append(names, name)
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		if err := lm.Save(seed); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if err := lm.RemoveMany(names); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkRemoveOneByOne measures the previous per-skill removal pattern
// (one Load+Save per name) for comparison with BenchmarkRemoveMany.
func BenchmarkRemoveOneByOne(b *testing.B) {
	dir := b.TempDir()
	lm := NewManager(dir)
	seed := &LocalLock{Version: currentVersion, Skills: make(map[string]*SkillEntry, 100)}
	names := make([]string, 0, 50)
	for i := 0; i < 100; i++ {
		name := fmt.Sprintf("skill-%03d", i)
		seed.Skills[name] = &SkillEntry{Source: "o/r", SourceType: "github", ComputedHash: "h"}
		if i < 50 {
			names = append(names, name)
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		if err := lm.Save(seed); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		for _, name := range names {
			if err := lm.Remove(name); err != nil {
				b.Fatal(err)
			}
		}
	}
}

// BenchmarkComputeHash measures directory hashing over a small fixture.
func BenchmarkComputeHash(b *testing.B) {
	dir := b.TempDir()
	skillDir := filepath.Join(dir, "my-skill")
	if err := os.MkdirAll(skillDir, 0755); err != nil {
		b.Fatal(err)
	}
	for _, name := range []string{"SKILL.md", "helper.md", "notes.md"} {
		if err := os.WriteFile(filepath.Join(skillDir, name), []byte("# My Skill content"), 0644); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := ComputeHash(skillDir); err != nil {
			b.Fatal(err)
		}
	}
}
