package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/woyin/skills-manager/internal/tool"
)

// fakeGitSleep installs a cross-platform Go fake `git` that sleeps a fixed
// duration (to emulate network-bound `git pull` latency) and logs its
// arguments. Returns a bin dir to prepend to PATH.
func fakeGitSleep(t testing.TB, seconds float64) (binDir, logPath string) {
	t.Helper()
	binDir, logPath, _ = installFakeProcess(t, "git", fakeProcessOptions{SleepMS: int(seconds * 1000)})
	return binDir, logPath
}

// makeFakeRepos creates n git-marked repos under a registry dir.
func makeFakeRepos(t testing.TB, n int) []namedRepo {
	t.Helper()
	regDir := t.TempDir()
	repos := make([]namedRepo, n)
	for i := 0; i < n; i++ {
		dir := filepath.Join(regDir, "skills", "cat", skillLabel(i))
		if err := os.MkdirAll(filepath.Join(dir, ".git"), 0755); err != nil {
			t.Fatal(err)
		}
		repos[i] = namedRepo{path: dir, label: skillLabel(i)}
	}
	return repos
}

func skillLabel(i int) string {
	const a = "abcdefghijklmnopqrstuvwxyz"
	if i < len(a) {
		return "skill-" + string(a[i])
	}
	return "skill-x" + skillLabel(i-len(a))
}

// silentEnv returns a copy of os.Environ() with stdout discarded by directing
// git's output to os.DevNull via the shell is not feasible here. Instead we
// keep the benchmark honest but suppress sm's own progress prints by swapping
// os.Stdout during the measured section.
func withSilentStdout(b *testing.B, fn func()) {
	orig := os.Stdout
	f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		b.Skipf("cannot open /dev/null: %v", err)
	}
	os.Stdout = f
	defer func() { os.Stdout = orig; f.Close() }()
	fn()
}

// withSilentStderr suppresses sm's own warning output during a benchmark.
func withSilentStderr(b *testing.B, fn func()) {
	orig := os.Stderr
	f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		b.Skipf("cannot open /dev/null: %v", err)
	}
	os.Stderr = f
	defer func() { os.Stderr = orig; f.Close() }()
	fn()
}

// BenchmarkBuildCopyInstallIndex measures the one-time global+project skill
// directory scan used by warnCopyInstallsStale.
func BenchmarkBuildCopyInstallIndex(b *testing.B) {
	b.Setenv("HOME", b.TempDir())
	dir := tool.GetGlobalSkillDir(tool.Claude)
	for i := 0; i < 100; i++ {
		if err := os.MkdirAll(filepath.Join(dir, fmt.Sprintf("skill-%03d", i)), 0755); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = buildCopyInstallIndex()
	}
}

// BenchmarkWarnCopyInstallsStaleBatch compares the batched index (one scan for
// all 100 skills) against the old per-skill scan (100 scans of every tool dir).
func BenchmarkWarnCopyInstallsStaleBatch(b *testing.B) {
	b.Setenv("HOME", b.TempDir())
	dir := tool.GetGlobalSkillDir(tool.Claude)
	names := make([]string, 100)
	for i := range names {
		names[i] = fmt.Sprintf("skill-%03d", i)
		if err := os.MkdirAll(filepath.Join(dir, names[i]), 0755); err != nil {
			b.Fatal(err)
		}
	}
	withSilentStderr(b, func() {
		b.Run("indexed", func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				idx := buildCopyInstallIndex()
				for _, n := range names {
					warnCopyInstallsStaleWith(idx, n)
				}
			}
		})
		b.Run("per-skill", func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				for _, n := range names {
					warnCopyInstallsStale(n)
				}
			}
		})
	})
}

// BenchmarkPullReposParallel measures the wall-clock of pulling many repos
// concurrently (16 repos, 50ms fake latency each). Compare against
// BenchmarkPullReposSerial16: serial would be ~16×50ms=800ms, parallel with
// 8 workers finishes in ~2 batches ≈ 100ms.
func BenchmarkPullReposParallel(b *testing.B) {
	binDir, _ := fakeGitSleep(b, 0.05)
	prependPath(b, binDir)
	repos := makeFakeRepos(b, 16)

	b.ResetTimer()
	withSilentStdout(b, func() {
		for i := 0; i < b.N; i++ {
			pullReposConcurrently(repos)
		}
	})
}

// BenchmarkPullReposSerial16 is the serial baseline: the same 16 repos pulled
// one at a time (the pre-optimization behavior). The ratio of this over the
// parallel benchmark is the speedup factor.
func BenchmarkPullReposSerial16(b *testing.B) {
	binDir, _ := fakeGitSleep(b, 0.05)
	prependPath(b, binDir)
	repos := makeFakeRepos(b, 16)

	b.ResetTimer()
	withSilentStdout(b, func() {
		for i := 0; i < b.N; i++ {
			for _, r := range repos {
				exec.Command("git", "-C", r.path, "pull", "--ff-only").Run()
			}
		}
	})
}
