// internal/symlink/symlink_test.go
package symlink

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestCreateSymlink(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "registry", "skills", "cloudflare", "my-skill")
	dst := filepath.Join(dir, "codex", "skills", "my-skill")

	os.MkdirAll(src, 0755)
	os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("# skill"), 0644)
	os.MkdirAll(filepath.Dir(dst), 0755)

	err := Create(src, dst)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	target, err := os.Readlink(dst)
	if err != nil {
		t.Fatalf("Readlink failed: %v", err)
	}
	if target != src {
		t.Errorf("Expected symlink to %s, got %s", src, target)
	}
}

func TestIsSymlink(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	os.MkdirAll(src, 0755)

	if IsSymlink(dst) {
		t.Error("Expected false for non-existent path")
	}

	Create(src, dst)
	if !IsSymlink(dst) {
		t.Error("Expected true for symlink")
	}
}

func TestVerifySymlink(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	os.MkdirAll(src, 0755)
	Create(src, dst)

	if !Verify(dst) {
		t.Error("Expected valid symlink")
	}

	os.RemoveAll(src)
	if Verify(dst) {
		t.Error("Expected broken symlink to be invalid")
	}
}

func TestCleanupBroken(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	os.MkdirAll(src, 0755)
	Create(src, dst)
	os.RemoveAll(src)

	removed, err := RemoveIfBroken(dst)
	if err != nil {
		t.Fatalf("RemoveIfBroken failed: %v", err)
	}
	if !removed {
		t.Error("Expected broken symlink to be removed")
	}
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		t.Error("Expected symlink to be gone")
	}
}

func TestFindSymlinksPointingTo(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst1 := filepath.Join(dir, "link1")
	dst2 := filepath.Join(dir, "link2")
	os.MkdirAll(src, 0755)
	Create(src, dst1)
	Create(src, dst2)

	links, err := FindPointingTo(dir, src)
	if err != nil {
		t.Fatalf("FindPointingTo failed: %v", err)
	}
	if len(links) != 2 {
		t.Errorf("Expected 2 symlinks, got %d", len(links))
	}
}

func TestFindSymlinksPointingToNormalizesRelativeTarget(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "registry", "skills", "global", "skill")
	link := filepath.Join(dir, "home", ".codex", "skills", "skill")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatalf("creating source: %v", err)
	}
	if err := Create(src, link); err != nil {
		t.Fatalf("creating symlink: %v", err)
	}

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd failed: %v", err)
	}
	relativeTarget, err := filepath.Rel(cwd, src)
	if err != nil {
		t.Fatalf("Rel failed: %v", err)
	}

	links, err := FindPointingTo(filepath.Join(dir, "home"), relativeTarget)
	if err != nil {
		t.Fatalf("FindPointingTo failed: %v", err)
	}
	if len(links) != 1 || links[0] != link {
		t.Fatalf("Expected symlink for relative target, got %v", links)
	}
}

func TestFindSymlinksPointingToFindsDanglingSymlink(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "registry", "skills", "global", "skill")
	link := filepath.Join(dir, "home", ".codex", "skills", "skill")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatalf("creating source: %v", err)
	}
	if err := Create(src, link); err != nil {
		t.Fatalf("creating symlink: %v", err)
	}
	if err := os.RemoveAll(src); err != nil {
		t.Fatalf("removing source: %v", err)
	}

	links, err := FindPointingTo(filepath.Join(dir, "home"), src)
	if err != nil {
		t.Fatalf("FindPointingTo failed: %v", err)
	}
	if len(links) != 1 || links[0] != link {
		t.Fatalf("Expected dangling symlink, got %v", links)
	}
}

func TestFindSymlinksPointingToCanonicalizesEquivalentPaths(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "registry", "skills", "global", "skill")
	link := filepath.Join(dir, "home", ".codex", "skills", "skill")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatalf("creating source: %v", err)
	}
	if err := Create(src, link); err != nil {
		t.Fatalf("creating symlink: %v", err)
	}

	target := src
	if strings.HasPrefix(target, "/var/") {
		target = "/private" + target
	} else if strings.HasPrefix(target, "/private/var/") {
		target = strings.TrimPrefix(target, "/private")
	} else {
		t.Skip("test only applies when temp paths expose /var equivalence")
	}

	links, err := FindPointingTo(filepath.Join(dir, "home"), target)
	if err != nil {
		t.Fatalf("FindPointingTo failed: %v", err)
	}
	if len(links) != 1 || links[0] != link {
		t.Fatalf("Expected canonicalized symlink match, got %v", links)
	}
}

// TestBuildIndexMatchesFindPointingTo verifies the batch index returns the
// same link sets as per-directory FindPointingTo, including dangling targets,
// relative link targets, and duplicate directories.
func TestBuildIndexMatchesFindPointingTo(t *testing.T) {
	root := t.TempDir()
	targetA := filepath.Join(root, "registry", "a")
	targetB := filepath.Join(root, "registry", "b")
	danglingTarget := filepath.Join(root, "registry", "gone")
	for _, d := range []string{targetA, targetB, danglingTarget} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	dir1 := filepath.Join(root, "d1")
	dir2 := filepath.Join(root, "d2")
	if err := os.MkdirAll(dir1, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir2, 0755); err != nil {
		t.Fatal(err)
	}
	link1 := filepath.Join(dir1, "a-link")
	link2 := filepath.Join(dir2, "a-link")
	link3 := filepath.Join(dir2, "b-link")
	link4 := filepath.Join(dir1, "dangling-link")
	if err := Create(targetA, link1); err != nil {
		t.Fatal(err)
	}
	if err := Create(targetA, link2); err != nil {
		t.Fatal(err)
	}
	if err := Create(targetB, link3); err != nil {
		t.Fatal(err)
	}
	if err := Create(danglingTarget, link4); err != nil {
		t.Fatal(err)
	}
	// Relative target link in dir1 pointing at targetA.
	rel, err := filepath.Rel(dir1, targetA)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rel, filepath.Join(dir1, "rel-link")); err != nil {
		t.Fatal(err)
	}
	// Make dangling-link actually dangling.
	if err := os.RemoveAll(danglingTarget); err != nil {
		t.Fatal(err)
	}

	// Duplicate dir1 must not duplicate results.
	idx := BuildIndex([]string{dir1, dir2, dir1, ""})
	for _, target := range []string{targetA, targetB, danglingTarget} {
		got, err := idx.FindPointingTo(target)
		if err != nil {
			t.Fatalf("Index.FindPointingTo(%s): %v", target, err)
		}
		var want []string
		for _, dir := range []string{dir1, dir2} {
			links, err := FindPointingTo(dir, target)
			if err != nil {
				t.Fatalf("FindPointingTo(%s, %s): %v", dir, target, err)
			}
			want = append(want, links...)
		}
		sort.Strings(got)
		sort.Strings(want)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("target %s: index=%v, FindPointingTo=%v", target, got, want)
		}
	}
}

// BenchmarkBuildIndexAndLookup measures one scan of 4 dirs + 50 lookups.
func BenchmarkBuildIndexAndLookup(b *testing.B) {
	dirs, targets := buildIndexBenchFixture(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		idx := BuildIndex(dirs)
		for _, target := range targets {
			if _, err := idx.FindPointingTo(target); err != nil {
				b.Fatal(err)
			}
		}
	}
}

// BenchmarkFindPointingToRepeated measures the old per-target scan pattern
// (WalkDir over every dir for every target) for comparison.
func BenchmarkFindPointingToRepeated(b *testing.B) {
	dirs, targets := buildIndexBenchFixture(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, target := range targets {
			for _, dir := range dirs {
				if _, err := FindPointingTo(dir, target); err != nil {
					b.Fatal(err)
				}
			}
		}
	}
}

func buildIndexBenchFixture(b *testing.B) (dirs, targets []string) {
	b.Helper()
	root := b.TempDir()
	const numDirs = 4
	const numTargets = 50
	dirs = make([]string, numDirs)
	for d := 0; d < numDirs; d++ {
		dirs[d] = filepath.Join(root, fmt.Sprintf("dir-%d", d))
		if err := os.MkdirAll(dirs[d], 0755); err != nil {
			b.Fatal(err)
		}
	}
	for i := 0; i < numTargets; i++ {
		target := filepath.Join(root, "registry", fmt.Sprintf("skill-%02d", i))
		if err := os.MkdirAll(target, 0755); err != nil {
			b.Fatal(err)
		}
		targets = append(targets, target)
		for d, dir := range dirs {
			if err := os.Symlink(target, filepath.Join(dir, fmt.Sprintf("skill-%02d-link-%d", i, d))); err != nil {
				b.Fatal(err)
			}
		}
	}
	return dirs, targets
}

func TestPointInside(t *testing.T) {
	dir := t.TempDir()
	registryDir := filepath.Join(dir, "registry")
	skillDir := filepath.Join(registryDir, "skills", "global", "my-skill")
	outsideDir := filepath.Join(dir, "other", "something")

	os.MkdirAll(skillDir, 0755)
	os.MkdirAll(outsideDir, 0755)

	// Symlink pointing inside registry
	linkInside := filepath.Join(dir, "home", ".codex", "skills", "my-skill")
	os.MkdirAll(filepath.Dir(linkInside), 0755)
	os.Symlink(skillDir, linkInside)

	if !PointInside(linkInside, registryDir) {
		t.Error("Expected true for symlink inside registry")
	}

	// Symlink pointing outside registry
	linkOutside := filepath.Join(dir, "home", ".codex", "skills", "external")
	os.Symlink(outsideDir, linkOutside)

	if PointInside(linkOutside, registryDir) {
		t.Error("Expected false for symlink outside registry")
	}

	// Non-symlink path
	if PointInside(filepath.Join(dir, "nonexistent"), registryDir) {
		t.Error("Expected false for non-existent path")
	}
}

func TestRemoveAllPath(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "to-remove")
	os.MkdirAll(target, 0755)

	if err := RemoveAll(target); err != nil {
		t.Fatalf("RemoveAll failed: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Error("Expected directory to be removed")
	}
}

func TestCreateAlreadyExists(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	os.MkdirAll(src, 0755)

	// Create initial symlink
	if err := os.Symlink(src, dst); err != nil {
		t.Fatalf("Failed to create initial symlink: %v", err)
	}

	// Creating again with same target should succeed (idempotent)
	err := Create(src, dst)
	if err != nil {
		t.Fatalf("Expected idempotent Create to succeed: %v", err)
	}
}

func TestCreateConflictTarget(t *testing.T) {
	dir := t.TempDir()
	src1 := filepath.Join(dir, "src1")
	src2 := filepath.Join(dir, "src2")
	dst := filepath.Join(dir, "dst")
	os.MkdirAll(src1, 0755)
	os.MkdirAll(src2, 0755)

	os.Symlink(src1, dst)

	// Creating with different target should fail
	err := Create(src2, dst)
	if err == nil {
		t.Error("Expected error when symlink exists with different target")
	}
}

func TestRemoveIfBrokenOnValidSymlink(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	os.MkdirAll(src, 0755)
	Create(src, dst)

	removed, err := RemoveIfBroken(dst)
	if err != nil {
		t.Fatalf("RemoveIfBroken failed: %v", err)
	}
	if removed {
		t.Error("Expected false for valid symlink")
	}
}

func TestRemoveIfBrokenOnNonSymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "regular-dir")
	os.MkdirAll(path, 0755)

	removed, err := RemoveIfBroken(path)
	if err != nil {
		t.Fatalf("RemoveIfBroken failed: %v", err)
	}
	if removed {
		t.Error("Expected false for non-symlink")
	}
}

func TestVerifyBrokenSymlink(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "broken")
	os.Symlink("/nonexistent/path", link)

	if Verify(link) {
		t.Error("Verify should return false for broken symlink")
	}
}

func TestVerifyRelativeSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	os.MkdirAll(target, 0755)

	link := filepath.Join(dir, "link")
	// Create relative symlink
	os.Symlink("target", link)

	if !Verify(link) {
		t.Error("Verify should return true for valid relative symlink")
	}
}

func TestVerifyNonSymlink(t *testing.T) {
	dir := t.TempDir()
	if Verify(dir) {
		t.Error("Verify should return false for directory")
	}
}

func TestVerifyBrokenSymlinkRemoved(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	os.MkdirAll(target, 0755)
	link := filepath.Join(dir, "link")
	os.Symlink(target, link)

	// Remove target to break symlink
	os.RemoveAll(target)

	removed, err := RemoveIfBroken(link)
	if err != nil {
		t.Fatalf("RemoveIfBroken failed: %v", err)
	}
	if !removed {
		t.Error("Should have removed broken symlink")
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Error("Broken symlink should be gone")
	}
}
