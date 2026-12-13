// Command powerloss is an isolated, reproducible power-loss (abrupt
// de-energisation) recovery harness for SkillsManager.
//
// Safety: every artefact lives in a freshly created os.MkdirTemp directory;
// the real CLI is always invoked with explicit --data/--registry/--profiles and
// a HOME pointed inside the temp tree, so no real user data, running instance or
// host service is touched. Nothing is installed; nothing outside the temp tree
// is written.
//
// Crash model: a SIGKILL cannot model power loss, because the page cache
// survives process death. This harness builds crash images instead - copies of
// the live on-disk state transformed the way an interrupted power supply leaves
// them (unsynced tail lost at sector granularity, torn in-place rewrite
// zero-filled, leftover temp file preserved) - and then starts fresh processes
// on those images. See docs/power-loss.md.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/woyin/skills-manager/internal/db"
)

const sector = 512

type result struct {
	Scenario string
	Check    string
	OK       bool
	Detail   string
}

type harness struct {
	root    string
	bin     string
	tmp     string
	seed    int64
	results []result
	notes   []result
}

type box struct {
	h    *harness
	dir  string
	data string
	reg  string
	prof string
	home string
	work string
}

func main() {
	var (
		binPath = flag.String("bin", "", "existing sm binary (default: build from the repo)")
		root    = flag.String("root", "", "repository root (default: git rev-parse --show-toplevel)")
		keep    = flag.Bool("keep", false, "keep the temp workspace after the run")
		seed    = flag.Int64("seed", 20261213, "deterministic crash-image seed")
		only    = flag.String("only", "", "comma separated scenario ids to run")
		jsonOut = flag.Bool("json", false, "print a JSON summary instead of the table")
	)
	flag.Parse()

	h := &harness{root: *root, seed: *seed}
	fail := func(format string, a ...any) {
		fmt.Fprintf(os.Stderr, "powerloss: "+format+"\n", a...)
		os.Exit(2)
	}

	if h.root == "" {
		out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
		if err != nil {
			fail("not inside a git worktree: %v", err)
		}
		h.root = strings.TrimSpace(string(out))
	}
	var err error
	if h.tmp, err = os.MkdirTemp("", "sm-powerloss-*"); err != nil {
		fail("creating temp workspace: %v", err)
	}
	h.bin = *binPath
	if h.bin == "" {
		h.bin = filepath.Join(h.tmp, "bin", "sm")
		if err = os.MkdirAll(filepath.Dir(h.bin), 0o755); err != nil {
			fail("creating bin dir: %v", err)
		}
		cmd := exec.Command("go", "build", "-o", h.bin, ".")
		cmd.Dir = h.root
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err = cmd.Run(); err != nil {
			fail("building CLI: %v", err)
		}
	}
	fmt.Fprintf(os.Stderr, "powerloss: repo=%s\npowerloss: bin=%s\npowerloss: workspace=%s\n\n", h.root, h.bin, h.tmp)

	selected := map[string]bool{}
	for _, id := range strings.Split(*only, ",") {
		if id = strings.TrimSpace(id); id != "" {
			selected[id] = true
		}
	}
	want := func(id string) bool { return len(selected) == 0 || selected[id] }

	if want("s1") {
		h.scenarioStaleBackupTemp()
	}
	if want("s2") {
		h.scenarioTornLatestArchive()
	}
	if want("s3") {
		h.scenarioLostWALTail()
	}
	if want("s4") {
		h.scenarioTruncatedDatabase()
	}
	if want("s5") {
		h.scenarioDamagedDatabasePendingWAL()
	}
	if want("s6") {
		h.scenarioTornProfile()
	}
	if want("s7") {
		h.scenarioFullCrashRecovery()
	}
	if want("s8") {
		h.scenarioQuarantineThenRestore()
	}
	if want("notes") || len(selected) == 0 {
		h.sourceNotes()
	}

	bad := 0
	for _, r := range h.results {
		if !r.OK {
			bad++
		}
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"workspace": h.tmp, "results": h.results, "notes": h.notes, "failed": bad})
	} else {
		printTable(h.results)
		for _, n := range h.notes {
			fmt.Printf("WARN  %-36s  %s\n", n.Check, n.Detail)
		}
		fmt.Printf("\n%d checks, %d failed\n", len(h.results), bad)
	}
	if *keep {
		fmt.Fprintf(os.Stderr, "workspace kept: %s\n", h.tmp)
	} else if bad == 0 {
		_ = os.RemoveAll(h.tmp)
	} else {
		fmt.Fprintf(os.Stderr, "workspace kept for inspection (failures): %s\n", h.tmp)
	}
	if bad > 0 {
		os.Exit(1)
	}
}

func printTable(rs []result) {
	scenW, checkW := 4, 5
	for _, r := range rs {
		if len(r.Scenario) > scenW {
			scenW = len(r.Scenario)
		}
		if len(r.Check) > checkW {
			checkW = len(r.Check)
		}
	}
	for _, r := range rs {
		status := "PASS"
		if !r.OK {
			status = "FAIL"
		}
		fmt.Printf("%s  %-*s  %-*s  %s\n", status, scenW, r.Scenario, checkW, r.Check, r.Detail)
	}
}

// note records an observation that is reported but does not change the exit
// status: it needs a human judgement about acceptable risk.
func (h *harness) note(check, format string, a ...any) {
	h.notes = append(h.notes, result{Check: check, Detail: fmt.Sprintf(format, a...)})
}

func (h *harness) record(scenario, check string, ok bool, format string, a ...any) {
	h.results = append(h.results, result{scenario, check, ok, fmt.Sprintf(format, a...)})
}

func (h *harness) newBox(name string) *box {
	dir := filepath.Join(h.tmp, name)
	b := &box{
		h:    h,
		dir:  dir,
		data: filepath.Join(dir, "data"),
		reg:  filepath.Join(dir, "registry"),
		prof: filepath.Join(dir, "profiles"),
		home: filepath.Join(dir, "home"),
		work: filepath.Join(dir, "work"),
	}
	for _, p := range []string{b.data, b.reg, b.prof, b.home, b.work, filepath.Join(dir, "tmp")} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			panic(err)
		}
	}
	return b
}

func (b *box) env() []string {
	var out []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "XDG_") || strings.HasPrefix(kv, "TMPDIR=") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "HOME="+b.home, "TMPDIR="+filepath.Join(b.dir, "tmp"))
}

func (b *box) cli(args ...string) (string, int) {
	cmd := exec.Command(b.h.bin, append([]string{
		"--data", b.data, "--registry", b.reg, "--profiles", b.prof,
	}, args...)...)
	cmd.Dir = b.work
	cmd.Env = b.env()
	var sb strings.Builder
	cmd.Stdout, cmd.Stderr = &sb, &sb
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		code = -1
	}
	return sb.String(), code
}

func (b *box) mustCLI(args ...string) string {
	out, code := b.cli(args...)
	if code != 0 {
		panic(fmt.Sprintf("sm %v failed (%d): %s", args, code, out))
	}
	return out
}

func (b *box) seedFixtures() {
	skill := filepath.Join(b.reg, "skills", "global", "demo", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(skill, []byte("demo v1\n"), 0o644); err != nil {
		panic(err)
	}
	b.mustCLI("profile", "create", "p1", "--skills", "demo")
}

func (b *box) seedDatabase(rows int) {
	d, err := db.Open(filepath.Join(b.data, "sm.db"))
	if err != nil {
		panic(err)
	}
	for i := 0; i < rows; i++ {
		if err := d.RecordInstallation(fmt.Sprintf("%s/proj%03d", b.work, i), "p1", []string{"demo"}, nil); err != nil {
			panic(err)
		}
	}
	if err := d.Close(); err != nil {
		panic(err)
	}
}

// liveDatabaseImage copies the on-disk database files while the database is
// still open - the exact state a power cut would freeze - after writing extra
// rows that a WAL-mode connection has not checkpointed.
func (b *box) liveDatabaseImage(dst string) {
	d, err := db.Open(filepath.Join(b.data, "sm.db"))
	if err != nil {
		panic(err)
	}
	for i := 0; i < 5; i++ {
		if err := d.RecordInstallation(fmt.Sprintf("%s/late%03d", b.work, i), "p1", []string{"demo"}, nil); err != nil {
			panic(err)
		}
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		panic(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		src := filepath.Join(b.data, "sm.db") + suffix
		if _, err := os.Stat(src); err != nil {
			continue
		}
		if err := copyFile(src, filepath.Join(dst, "sm.db"+suffix)); err != nil {
			panic(err)
		}
	}
	if err := d.Close(); err != nil {
		panic(err)
	}
}

func (b *box) applyDatabaseImage(src string) {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		_ = os.Remove(filepath.Join(b.data, "sm.db") + suffix)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		s := filepath.Join(src, "sm.db"+suffix)
		if _, err := os.Stat(s); err != nil {
			continue
		}
		if err := copyFile(s, filepath.Join(b.data, "sm.db")+suffix); err != nil {
			panic(err)
		}
	}
}

func snapshot(root string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		sum, err := fileSum(p)
		if err != nil {
			return err
		}
		out[rel] = sum
		return nil
	})
	return out, err
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func diffSnapshots(want, got map[string]string) string {
	var diffs []string
	for k, v := range want {
		if got[k] != v {
			diffs = append(diffs, "changed:"+k)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			diffs = append(diffs, "extra:"+k)
		}
	}
	if len(diffs) == 0 {
		return "identical"
	}
	return strings.Join(diffs, ",")
}

func (b *box) registrySnapshot() map[string]string {
	s, err := snapshot(b.reg)
	if err != nil {
		panic(err)
	}
	return s
}

func (b *box) profilesSnapshot() map[string]string {
	s, err := snapshot(b.prof)
	if err != nil {
		panic(err)
	}
	return s
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Sync(), out.Close())
}
