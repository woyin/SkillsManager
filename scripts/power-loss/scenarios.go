package main

import (
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// crash-image primitives
//
// They model what an interrupted power supply leaves on disk: a lost unsynced
// tail, a torn 512-byte sector, a zero-filled in-place rewrite, and a temp file
// left behind by a rename that never happened.
// ---------------------------------------------------------------------------

// truncateLostTail cuts the file at keepBytes, as if the last unsynced write
// never reached the platter.
func truncateLostTail(path string, keepBytes int64) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if keepBytes >= info.Size() {
		return nil
	}
	if keepBytes < 0 {
		keepBytes = 0
	}
	return os.Truncate(path, keepBytes)
}

// tornInPlace keeps the first keep bytes, zero-fills the remainder of the
// original length and appends a half-written trailing sector. This is the
// failure mode of a non-atomic rewrite such as os.WriteFile.
func tornInPlace(path string, keep int64, rnd *rand.Rand) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if keep < 0 || keep > int64(len(data)) {
		keep = int64(len(data)) / 2
	}
	out := make([]byte, len(data))
	copy(out, data[:keep])
	junk := int(rnd.Intn(sector))
	if junk > 0 {
		tail := make([]byte, junk)
		rnd.Read(tail)
		out = append(out, tail...)
	}
	return os.WriteFile(path, out, 0o600)
}

// tornSQLiteWAL truncates a write-ahead log in the middle of a frame, which is
// what a lost tail looks like to SQLite recovery.
func tornSQLiteWAL(path string, rnd *rand.Rand) (int64, int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, 0, err
	}
	size := info.Size()
	const walHeader, frameOverhead, pageSize = 32, 24, 4096
	frame := int64(frameOverhead + pageSize)
	if size <= walHeader+frame {
		return size, size, nil
	}
	frames := (size - walHeader) / frame
	keepFrames := frames / 2
	if keepFrames < 1 {
		keepFrames = 1
	}
	keep := walHeader + keepFrames*frame + int64(rnd.Intn(int(frame)-1))
	if err = os.Truncate(path, keep); err != nil {
		return size, keep, err
	}
	return size, keep, nil
}

// leftoverBackupTemp recreates the partially written temp archive that a backup
// leaves behind when power fails between CreateTemp and the publishing rename.
func (b *box) leftoverBackupTemp(name, fullArchive string) (string, error) {
	src, err := os.ReadFile(fullArchive)
	if err != nil {
		return "", err
	}
	path := filepath.Join(b.data, "backups", name)
	if err = os.WriteFile(path, src[:len(src)/3], 0o600); err != nil {
		return "", err
	}
	return path, nil
}

func (b *box) backupsDir() string { return filepath.Join(b.data, "backups") }

func (b *box) dbPath() string { return filepath.Join(b.data, "sm.db") }

// sqliteQuery runs the host sqlite3 CLI against a private copy of the database
// so that the probe cannot create journal files beside the observed state.
func sqliteQuery(path, sql string) (string, error) {
	dir, err := os.MkdirTemp("", "sm-sqlite-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	copyPath := filepath.Join(dir, "probe.db")
	if err := copyFile(path, copyPath); err != nil {
		return "", err
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); err == nil {
			if err := copyFile(path+suffix, copyPath+suffix); err != nil {
				return "", err
			}
		}
	}
	out, err := exec.Command("sqlite3", copyPath, sql).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return strings.TrimSpace(string(out) + string(ee.Stderr)), nil
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (b *box) integrity(path string) string {
	out, err := sqliteQuery(path, "PRAGMA integrity_check;")
	if err != nil {
		return "error: " + err.Error()
	}
	return out
}

func (b *box) installationCount(path string) string {
	out, err := sqliteQuery(path, "SELECT count(*) FROM installations;")
	if err != nil {
		return "error: " + err.Error()
	}
	return out
}

func (b *box) rand() *rand.Rand {
	return rand.New(rand.NewSource(b.h.seed + int64(len(b.dir))))
}

func summarize(out string, max int) string {
	s := strings.TrimSpace(strings.ReplaceAll(out, "\n", " | "))
	if len(s) > max {
		s = s[:max] + "..."
	}
	return s
}

// ---------------------------------------------------------------------------
// S1: a backup was in flight when power failed, leaving a torn .backup-* temp
// file. The previously published archive is intact; recovery must ignore the
// leftover and still restore.
// ---------------------------------------------------------------------------
func (h *harness) scenarioStaleBackupTemp() {
	const id = "s1-stale-backup-temp"
	b := h.newBox("s1")
	b.seedFixtures()
	want := b.registrySnapshot()
	b.mustCLI("backup", "--name", "b0")
	archive := filepath.Join(b.backupsDir(), "b0.tar.gz")

	leftover, err := b.leftoverBackupTemp(".backup-1234567890", archive)
	if err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}
	if err := tornInPlace(filepath.Join(b.prof, "p1.json"), -1, b.rand()); err != nil {
		h.record(id, "setup", false, "profile torn: %v", err)
		return
	}
	out, code := b.cli("restore", "--latest")
	h.record(id, "restore-exit", code == 0, "exit=%d out=%s", code, summarize(out, 160))

	diff := diffSnapshots(want, b.registrySnapshot())
	h.record(id, "registry-restored", diff == "identical", "%s", diff)
	_, statErr := os.Stat(leftover)
	h.record(id, "leftover-not-restored", statErr == nil, "torn temp still present=%v", statErr == nil)
}

// ---------------------------------------------------------------------------
// S2: the newest archive is torn (an implementation that publishes before its
// data is durable). restore --latest must fail loudly and keep the live
// configuration intact; restoring the older good archive must work.
// ---------------------------------------------------------------------------
func (h *harness) scenarioTornLatestArchive() {
	const id = "s2-torn-latest-archive"
	b := h.newBox("s2")
	b.seedFixtures()
	want := b.registrySnapshot()
	b.mustCLI("backup", "--name", "b0")
	good := filepath.Join(b.backupsDir(), "b0.tar.gz")

	changed := filepath.Join(b.reg, "skills", "global", "demo", "SKILL.md")
	if err := os.WriteFile(changed, []byte("demo v2\n"), 0o644); err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}
	current, _ := fileSum(changed)

	raw, err := os.ReadFile(good)
	if err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}
	torn := filepath.Join(b.backupsDir(), "b1.tar.gz")
	if err = os.WriteFile(torn, raw[:len(raw)/2], 0o600); err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}
	now := time.Now().Add(time.Minute)
	if err = os.Chtimes(torn, now, now); err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}

	out, code := b.cli("restore", "--latest")
	h.record(id, "torn-archive-rejected", code != 0, "exit=%d out=%s", code, summarize(out, 160))
	after, _ := fileSum(changed)
	h.record(id, "live-not-replaced", after == current, "content preserved=%v", after == current)

	out, code = b.cli("restore", "b0")
	diff := diffSnapshots(want, b.registrySnapshot())
	h.record(id, "good-archive-restores", code == 0 && diff == "identical", "exit=%d diff=%s", code, diff)
}

// ---------------------------------------------------------------------------
// S3: the WAL lost part of its unsynced tail, the normal power-loss shape for
// journal_mode=WAL with synchronous=NORMAL. SQLite must recover to a
// consistent state and the application must keep working.
// ---------------------------------------------------------------------------
func (h *harness) scenarioLostWALTail() {
	const id = "s3-lost-wal-tail"
	b := h.newBox("s3")
	b.seedFixtures()
	b.seedDatabase(20)

	image := filepath.Join(b.dir, "crash-image")
	b.liveDatabaseImage(image)

	size, keep, err := tornSQLiteWAL(filepath.Join(image, "sm.db-wal"), b.rand())
	if err != nil {
		h.record(id, "setup", false, "wal: %v", err)
		return
	}
	b.applyDatabaseImage(image)
	h.record(id, "wal-truncated", keep < size, "wal %d -> %d bytes", size, keep)

	out, code := b.cli("backup", "--name", "after-crash")
	h.record(id, "backup-after-crash", code == 0, "exit=%d out=%s", code, summarize(out, 160))

	integ := b.integrity(b.dbPath())
	h.record(id, "integrity-after-recovery", integ == "ok", "%s", integ)

	rows := b.installationCount(b.dbPath())
	n, convErr := strconv.Atoi(strings.TrimSpace(rows))
	h.record(id, "rows-within-bracket", convErr == nil && n >= 20 && n <= 25, "rows=%s expected 20..25", rows)

	out, code = b.cli("backup", "--name", "after-recovery-2")
	h.record(id, "writable-after-recovery", code == 0, "exit=%d out=%s", code, summarize(out, 160))
}

// ---------------------------------------------------------------------------
// S4: the database lost its unsynced tail with no pending WAL. restore must
// detect the corrupt database, quarantine it and recover from the archive.
// ---------------------------------------------------------------------------
func (h *harness) scenarioTruncatedDatabase() {
	const id = "s4-truncated-database"
	b := h.newBox("s4")
	b.seedFixtures()
	b.seedDatabase(20)
	want := b.registrySnapshot()
	b.mustCLI("backup", "--name", "b0")
	rowsBefore := b.installationCount(b.dbPath())

	info, err := os.Stat(b.dbPath())
	if err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(b.dbPath() + suffix)
	}
	if err = truncateLostTail(b.dbPath(), info.Size()/2); err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}
	damaged := b.integrity(b.dbPath())
	h.record(id, "image-is-corrupt", damaged != "ok", "%s", summarize(damaged, 80))

	out, code := b.cli("restore", "--latest")
	h.record(id, "restore-exit", code == 0, "exit=%d out=%s", code, summarize(out, 200))

	diff := diffSnapshots(want, b.registrySnapshot())
	h.record(id, "registry-restored", diff == "identical", "%s", diff)
	integ := b.integrity(b.dbPath())
	h.record(id, "integrity-after-restore", integ == "ok", "%s", integ)
	rowsAfter := b.installationCount(b.dbPath())
	h.record(id, "rows-restored", rowsAfter == rowsBefore, "before=%s after=%s", rowsBefore, rowsAfter)
}

// ---------------------------------------------------------------------------
// S5: same truncated database, but a non-empty -wal survived the crash, which
// is the common running state of the application. The documented behaviour is
// to REFUSE: never quarantine a database whose WAL may belong to a live writer.
// What must hold after a refusal is that every original byte is untouched.
// ---------------------------------------------------------------------------
func (h *harness) scenarioDamagedDatabasePendingWAL() {
	const id = "s5-damaged-db-pending-wal-refused"
	b := h.newBox("s5")
	b.seedFixtures()
	b.seedDatabase(20)
	b.mustCLI("backup", "--name", "good")

	image := filepath.Join(b.dir, "crash-image")
	b.liveDatabaseImage(image)
	main := filepath.Join(image, "sm.db")
	info, err := os.Stat(main)
	if err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}
	if err = truncateLostTail(main, info.Size()/2); err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}
	b.applyDatabaseImage(image)
	walSize := int64(-1)
	if walInfo, statErr := os.Stat(b.dbPath() + "-wal"); statErr == nil {
		walSize = walInfo.Size()
	}
	h.record(id, "pending-wal-present", walSize > 0, "wal_size=%d", walSize)

	before, err := b.databaseGroupHashes()
	if err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}

	out, code := b.cli("restore", "--latest")
	h.record(id, "refuses-by-default", code != 0, "exit=%d out=%s", code, summarize(out, 160))
	h.record(id, "refusal-names-wal", strings.Contains(out, "sm.db-wal") && strings.Contains(out, "may be active"),
		"message=%s", summarize(out, 120))

	after, err := b.databaseGroupHashes()
	if err != nil {
		h.record(id, "originals-preserved", false, "rehash: %v", err)
		return
	}
	h.record(id, "originals-preserved", sameHashes(before, after, "sm.db", "sm.db-wal"),
		"db and wal before/after refusal: %s", describeHashes(before, after, "sm.db", "sm.db-wal"))
	h.record(id, "database-still-damaged", b.integrity(b.dbPath()) != "ok", "integrity=%s", summarize(b.integrity(b.dbPath()), 60))

	// The refusal must not have published a half-restored state either.
	files, _ := os.ReadDir(b.backupsDir())
	named := 0
	for _, f := range files {
		if f.Name() == "good.tar.gz" {
			named++
		}
	}
	h.record(id, "good-archive-intact", named == 1, "good.tar.gz present=%d", named)
}

// ---------------------------------------------------------------------------
// S6: a profile was rewritten in place when power failed (os.WriteFile is not
// atomic). Listing must not crash and restore must return the exact bytes.
// ---------------------------------------------------------------------------
func (h *harness) scenarioTornProfile() {
	const id = "s6-torn-profile"
	b := h.newBox("s6")
	b.seedFixtures()
	wantProfiles := b.profilesSnapshot()
	b.mustCLI("backup", "--name", "b0")

	target := filepath.Join(b.prof, "p1.json")
	if err := tornInPlace(target, 12, b.rand()); err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}

	out, code := b.cli("profile", "list")
	h.record(id, "list-no-panic", code >= 0 && !strings.Contains(strings.ToLower(out), "panic"), "exit=%d out=%s", code, summarize(out, 160))
	showOut, showCode := b.cli("profile", "show", "p1")
	h.record(id, "show-no-panic", showCode >= 0 && !strings.Contains(strings.ToLower(showOut), "panic"), "exit=%d out=%s", showCode, summarize(showOut, 120))
	if code == 0 && showCode != 0 {
		h.note("torn-profile-visibility", "sm profile list exits 0 and still lists p1 while sm profile show reports the corruption; a power-loss-damaged profile is invisible in the list view")
	}

	out, code = b.cli("restore", "--latest")
	h.record(id, "restore-exit", code == 0, "exit=%d out=%s", code, summarize(out, 200))
	diff := diffSnapshots(wantProfiles, b.profilesSnapshot())
	h.record(id, "profiles-byte-identical", diff == "identical", "%s", diff)
}

// ---------------------------------------------------------------------------
// S7: everything at once - torn profile, truncated database, leftover temp
// archive. One restore must return the box to the last good snapshot.
// ---------------------------------------------------------------------------
func (h *harness) scenarioFullCrashRecovery() {
	const id = "s7-full-crash-recovery"
	b := h.newBox("s7")
	b.seedFixtures()
	b.seedDatabase(20)
	wantReg := b.registrySnapshot()
	wantProf := b.profilesSnapshot()
	b.mustCLI("backup", "--name", "good")
	archive := filepath.Join(b.backupsDir(), "good.tar.gz")

	if _, err := b.leftoverBackupTemp(".backup-9999", archive); err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}
	if err := tornInPlace(filepath.Join(b.prof, "p1.json"), 8, b.rand()); err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}
	info, err := os.Stat(b.dbPath())
	if err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}
	if err = truncateLostTail(b.dbPath(), info.Size()/2); err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}

	out, code := b.cli("restore", "--latest")
	h.record(id, "restore-exit", code == 0, "exit=%d out=%s", code, summarize(out, 240))
	diffReg := diffSnapshots(wantReg, b.registrySnapshot())
	h.record(id, "registry-identical", diffReg == "identical", "%s", diffReg)
	diffProf := diffSnapshots(wantProf, b.profilesSnapshot())
	h.record(id, "profiles-identical", diffProf == "identical", "%s", diffProf)
	integ := b.integrity(b.dbPath())
	h.record(id, "integrity-ok", integ == "ok", "%s", summarize(integ, 100))
	rows := b.installationCount(b.dbPath())
	h.record(id, "rows-restored", rows == "20", "rows=%s expected 20", rows)
}

// ---------------------------------------------------------------------------
// S8: the documented manual recovery for a post-crash damaged database. After
// confirming that no process holds the database, the WHOLE group (main file,
// -wal, -shm, -journal) is moved into a quarantine directory, and only then is a
// NAMED good backup restored. Originals are kept for forensics, never deleted,
// and no --force flag is involved.
// ---------------------------------------------------------------------------
func (h *harness) scenarioQuarantineThenRestore() {
	const id = "s8-quarantine-then-restore"
	b := h.newBox("s8")
	b.seedFixtures()
	b.seedDatabase(20)
	wantReg := b.registrySnapshot()
	wantProf := b.profilesSnapshot()
	b.mustCLI("backup", "--name", "good")

	image := filepath.Join(b.dir, "crash-image")
	b.liveDatabaseImage(image)
	main := filepath.Join(image, "sm.db")
	info, err := os.Stat(main)
	if err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}
	if err = truncateLostTail(main, info.Size()/2); err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}
	b.applyDatabaseImage(image)

	out, code := b.cli("restore", "--latest")
	h.record(id, "blocked-before-quarantine", code != 0, "exit=%d out=%s", code, summarize(out, 140))

	before, err := b.databaseGroupHashes()
	if err != nil {
		h.record(id, "setup", false, "%v", err)
		return
	}

	// Step 1 of the runbook: no live connection may hold the database.
	holder, holderErr := b.databaseHolder()
	h.record(id, "no-active-holder", holder == "" && holderErr == nil, "holder=%q err=%v", holder, holderErr)

	// Step 2: move the whole group, never delete it.
	quarantine := filepath.Join(b.dir, "quarantine@"+strconv.FormatInt(time.Now().UnixNano(), 10))
	if err = os.MkdirAll(quarantine, 0o700); err != nil {
		h.record(id, "quarantine-move", false, "%v", err)
		return
	}
	moved := 0
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		src := b.dbPath() + suffix
		if _, err := os.Stat(src); err != nil {
			continue
		}
		if err = os.Rename(src, filepath.Join(quarantine, "sm.db"+suffix)); err != nil {
			h.record(id, "quarantine-move", false, "moving %s: %v", suffix, err)
			return
		}
		moved++
	}
	h.record(id, "quarantine-move", moved >= 2, "moved %d file(s) to %s", moved, filepath.Base(quarantine))

	kept, err := hashesIn(quarantine)
	if err != nil {
		h.record(id, "originals-kept", false, "%v", err)
		return
	}
	h.record(id, "originals-kept", sameHashes(before, kept, "sm.db", "sm.db-wal"),
		"quarantined copies match the crashed bytes: %s", describeHashes(before, kept, "sm.db", "sm.db-wal"))

	// Step 3: restore a NAMED backup, not --latest (the newest archive may be torn).
	out, code = b.cli("restore", "good")
	h.record(id, "restore-named-backup", code == 0, "exit=%d out=%s", code, summarize(out, 180))
	diffReg := diffSnapshots(wantReg, b.registrySnapshot())
	h.record(id, "registry-identical", diffReg == "identical", "%s", diffReg)
	diffProf := diffSnapshots(wantProf, b.profilesSnapshot())
	h.record(id, "profiles-identical", diffProf == "identical", "%s", diffProf)
	integ := b.integrity(b.dbPath())
	h.record(id, "integrity-ok", integ == "ok", "%s", summarize(integ, 80))
	rows := b.installationCount(b.dbPath())
	h.record(id, "rows-restored", rows == "20", "rows=%s expected 20", rows)

	// Step 4: a fresh baseline backup must work after recovery.
	out, code = b.cli("backup", "--name", "post-recovery")
	h.record(id, "new-baseline-backup", code == 0, "exit=%d out=%s", code, summarize(out, 120))
}

// databaseGroupHashes hashes the SQLite file group (main file and its sidecars)
// inside dir, keyed by file name so two directories can be compared directly.
func groupHashes(dir string) (map[string]string, error) {
	out := map[string]string{}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		name := "sm.db" + suffix
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err != nil {
			continue
		}
		sum, err := fileSum(path)
		if err != nil {
			return nil, err
		}
		out[name] = sum
	}
	return out, nil
}

func (b *box) databaseGroupHashes() (map[string]string, error) { return groupHashes(b.data) }

func hashesIn(dir string) (map[string]string, error) { return groupHashes(dir) }

func sameHashes(a, b map[string]string, keys ...string) bool {
	if len(keys) == 0 {
		return false
	}
	for _, k := range keys {
		if a[k] == "" || a[k] != b[k] {
			return false
		}
	}
	return true
}

func describeHashes(a, b map[string]string, keys ...string) string {
	var parts []string
	for _, k := range keys {
		switch {
		case a[k] == "" && b[k] == "":
			parts = append(parts, k+"=absent")
		case b[k] == "":
			parts = append(parts, k+"=LOST")
		case a[k] == b[k]:
			parts = append(parts, k+"=identical")
		default:
			parts = append(parts, k+"=CHANGED")
		}
	}
	return strings.Join(parts, " ")
}

// databaseHolder reports a process that currently holds the database file, so a
// runbook step "no live connection" can be checked rather than assumed.
func (b *box) databaseHolder() (string, error) {
	if _, err := exec.LookPath("lsof"); err != nil {
		return "", nil
	}
	out, err := exec.Command("lsof", "-t", b.dbPath()).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", nil // lsof exits 1 when nothing holds the file
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// sourceNotes reports durability observations that come from reading the
// implementation rather than from a crash image, so they stay advisory.
func (h *harness) sourceNotes() {
	files, err := filepath.Glob(filepath.Join(h.root, "internal", "backup", "*.go"))
	if err != nil || len(files) == 0 {
		return
	}
	fileSyncs, dirSyncs := 0, 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		text := string(data)
		fileSyncs += strings.Count(text, ".Sync()")
		dirSyncs += strings.Count(text, "O_DIRECTORY")
	}
	h.note("publish/publish-order", "internal/backup syncs %d file handle(s); directory handles opened for fsync: %d", fileSyncs, dirSyncs)
	if dirSyncs == 0 {
		h.note("rename-durability", "archive/restore renames run without a parent-directory fsync, so durability of the publish step depends on filesystem ordering (not verified on a real kernel here)")
	}
}

var _ = fmt.Sprintf
