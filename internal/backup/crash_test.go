//go:build !windows

// internal/backup/crash_test.go 用真实 SIGKILL 覆盖三个崩溃窗口：
//  1. 备份发布（rename）之前——旧归档必须完好，重启后仍可备份/还原；
//  2. 恢复的多文件替换中途——会留下混合内容，必须能从已发布的 pre-restore 归档显式恢复；
//  3. 恢复的 SQLite 提交中途——旧库可能被截断，恢复路径必须仍然收敛到一致状态。
//
// 崩溃点不依赖生产代码中的测试钩子：由文件系统可观测量触发，命中窗口后先 SIGSTOP
// 冻结子进程（消除"检测到"与"终止"之间的漂移），再 SIGKILL，并断言终止信号确为
// SIGKILL。所有断言只读隔离的 t.TempDir，不触碰真实数据。

package backup

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

const (
	crashModeEnv    = "SM_BACKUP_CRASH_MODE"
	crashRootEnv    = "SM_BACKUP_CRASH_ROOT"
	crashArchiveEnv = "SM_BACKUP_CRASH_ARCHIVE"

	crashFiles   = 240 // 注册表文件数：决定多文件替换窗口的宽度
	crashFileLen = 16 << 10
	crashDBBlob  = 24 << 20 // 数据库提交窗口：让 copyDatabase 持续数十毫秒
	crashPoll    = 500 * time.Microsecond
	crashTimeout = 60 * time.Second
)

// errWindowMissed 表示子进程在被观测到之前就正常结束了（通常是 CI 负载把轮询延迟
// 到窗口之后）。它只触发重试，绝不掩盖断言失败。
var errWindowMissed = errors.New("crash window missed")

// crashAttempt 在全新的夹具上重试崩溃场景：只有窗口未命中时重试，真正的断言失败
// 立即终止。
func crashAttempt(t *testing.T, body func(t *testing.T) error) {
	t.Helper()
	for attempt := 1; attempt <= 3; attempt++ {
		var err error
		if attempt == 1 {
			err = body(t)
		} else {
			t.Run(fmt.Sprintf("retry-%d", attempt), func(t *testing.T) { err = body(t) })
		}
		if !errors.Is(err, errWindowMissed) {
			if err != nil {
				t.Fatalf("%v", err)
			}
			return
		}
		t.Logf("第 %d 次未命中崩溃窗口，重试", attempt)
	}
	t.Fatalf("连续 3 次未命中崩溃窗口，无法验证崩溃语义")
}

// TestHelperCrashProcess 是崩溃测试的子进程入口，仅在 SM_BACKUP_CRASH_MODE 下执行；
// 正常测试运行中永远跳过。
func TestHelperCrashProcess(t *testing.T) {
	mode := os.Getenv(crashModeEnv)
	if mode == "" {
		t.Skip("helper process only")
	}
	root := os.Getenv(crashRootEnv)
	m := New(filepath.Join(root, "data"), filepath.Join(root, "registry"), filepath.Join(root, "profiles"))
	var err error
	switch mode {
	case "backup":
		_, err = m.Backup("crash-window")
	case "restore":
		err = m.Restore(os.Getenv(crashArchiveEnv))
	default:
		err = fmt.Errorf("unknown crash mode %q", mode)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "child %s failed: %v\n", mode, err)
		os.Exit(3)
	}
	os.Exit(0)
}

// TestCrashDuringBackupPublishKeepsPreviousArchive：备份在写归档的中途被杀，
// 不能发布半成品，也不能影响已有归档。
func TestCrashDuringBackupPublishKeepsPreviousArchive(t *testing.T) {
	t.Parallel()
	crashAttempt(t, func(t *testing.T) error {
		live := newCrashFixture(t)
		seedSkills(t, live.registry, "old", crashFiles)
		seedMarker(t, filepath.Join(live.data, "sm.db"), 5, 0)
		keep, err := live.m.Backup("keep")
		must(t, err)
		keepSum := fileHash(t, keep)
		backups := filepath.Join(live.data, "backups")
		published := filepath.Join(backups, "crash-window.tar.gz")

		cmd, log := startChild(t, live.root, "backup", "")
		// 崩溃窗口：临时归档已写出至少 64 KiB，但最终文件名尚未出现。
		hit := pollUntil(crashTimeout, func() bool {
			for _, tmp := range globPaths(t, filepath.Join(backups, ".backup-*")) {
				if info, err := os.Stat(tmp); err == nil && info.Size() >= 64<<10 {
					return true
				}
			}
			return false
		})
		if !hit {
			abortChild(cmd, log)
			return errWindowMissed
		}
		freezeAndKill(t, cmd, log)

		// 崩溃点证据：只有未发布的临时文件，最终归档不存在。
		temps := globPaths(t, filepath.Join(backups, ".backup-*"))
		if len(temps) != 1 {
			t.Fatalf("残留临时归档 = %v，期望 1 个", temps)
		}
		if _, err := os.Stat(published); !os.IsNotExist(err) {
			t.Fatalf("半成品归档被发布：%v", err)
		}
		// 旧归档逐字节未变，且残留临时文件不计入 List。
		if got := fileHash(t, keep); got != keepSum {
			t.Fatal("崩溃的备份改写了已有归档")
		}
		listed, err := live.m.List()
		must(t, err)
		if len(listed) != 1 || listed[0].Name != "keep" {
			t.Fatalf("List = %+v，期望只有 keep", listed)
		}
		// 重启：新的 Manager 能继续备份，并能还原旧归档到一致状态。
		restarted := New(live.data, live.registry, live.profiles)
		if _, err := restarted.Backup("after-restart"); err != nil {
			t.Fatalf("重启后备份失败: %v", err)
		}
		if err := restarted.Restore(keep); err != nil {
			t.Fatalf("重启后还原旧归档失败: %v", err)
		}
		assertConsistent(t, live, "old", 5)
		return nil
	})
}

// TestCrashMidRestoreFileReplacementIsRecoverable：恢复在多文件替换中途被杀，
// 留下混合内容；必须能通过显式恢复 pre-restore 归档回到替换前的一致状态。
func TestCrashMidRestoreFileReplacementIsRecoverable(t *testing.T) {
	t.Parallel()
	crashAttempt(t, func(t *testing.T) error {
		live := newCrashFixture(t)
		source := newCrashFixture(t)
		seedSkills(t, live.registry, "old", crashFiles)
		seedMarker(t, filepath.Join(live.data, "sm.db"), 1, 0)
		seedSkills(t, source.registry, "new", crashFiles)
		seedMarker(t, filepath.Join(source.data, "sm.db"), 2, 0)
		archive, err := source.m.Backup("restore-source")
		must(t, err)

		cmd, log := startChild(t, live.root, "restore", archive)
		// 崩溃窗口：部分文件已被替换成新内容。
		hit := pollUntil(crashTimeout, func() bool {
			return scanSkills(live.registry, "new-").matched >= 3
		})
		if !hit {
			abortChild(cmd, log)
			return errWindowMissed
		}
		freezeAndKill(t, cmd, log)

		mixed := scanSkills(live.registry, "new-")
		t.Logf("崩溃后注册表: 新内容=%d 旧内容=%d 缺失=%d", mixed.matched, mixed.other, mixed.missing)
		if mixed.matched == 0 || mixed.matched == crashFiles {
			t.Fatalf("SIGKILL 未落在替换窗口内: %+v", mixed)
		}
		// 混合内容不是一致状态：这正是必须显式恢复而不能"当作成功"的理由。

		// pre-restore 归档在第一次替换之前就已原子发布，是唯一可信的一致状态来源。
		pres := globPaths(t, filepath.Join(live.data, "backups", "pre-restore-*.tar.gz"))
		if len(pres) != 1 {
			t.Fatalf("pre-restore 归档 = %v，期望 1 个", pres)
		}
		restarted := New(live.data, live.registry, live.profiles)
		if err := restarted.Restore(pres[0]); err != nil {
			t.Fatalf("显式恢复 pre-restore 归档失败: %v", err)
		}
		assertConsistent(t, live, "old", 1)
		if left := globPaths(t, filepath.Join(live.data, "backups", "pre-restore-*.tar.gz")); len(left) != 2 {
			t.Fatalf("恢复过程应额外留下一份新的 pre-restore 归档，实际 %v", left)
		}
		return nil
	})
}

// TestCrashDuringDatabaseCommitIsRecoverable：恢复在所有文件替换完成后、SQLite
// 提交中途被杀；旧库可能被截断，恢复路径必须仍然收敛到一致状态。
func TestCrashDuringDatabaseCommitIsRecoverable(t *testing.T) {
	t.Parallel()
	crashAttempt(t, func(t *testing.T) error {
		live := newCrashFixture(t)
		source := newCrashFixture(t)
		seedSkills(t, live.registry, "old", crashFiles)
		seedMarker(t, filepath.Join(live.data, "sm.db"), 1, 0)
		seedSkills(t, source.registry, "new", crashFiles)
		seedMarker(t, filepath.Join(source.data, "sm.db"), 2, crashDBBlob)
		archive, err := source.m.Backup("restore-source")
		must(t, err)

		liveDB := filepath.Join(live.data, "sm.db")
		before, err := os.Stat(liveDB)
		must(t, err)

		cmd, log := startChild(t, live.root, "restore", archive)
		// 崩溃窗口：多文件替换阶段已结束，数据库提交已开始（目标文件被改写或出现
		// 旁路日志）。
		hit := pollUntil(crashTimeout, func() bool {
			if scanSkills(live.registry, "new-").matched != crashFiles {
				return false
			}
			info, statErr := os.Stat(liveDB)
			if statErr != nil || info.Size() != before.Size() {
				return true
			}
			return len(globPaths(t, liveDB+"-journal")) > 0
		})
		if !hit {
			abortChild(cmd, log)
			return errWindowMissed
		}
		freezeAndKill(t, cmd, log)

		if got := scanSkills(live.registry, "new-"); got.matched != crashFiles || got.missing != 0 {
			t.Fatalf("崩溃时应已完成文件替换: %+v", got)
		}
		info, statErr := os.Stat(liveDB)
		size := int64(-1)
		if statErr == nil {
			size = info.Size()
		}
		t.Logf("崩溃后 sm.db 大小=%d（替换前 %d，归档内约 %d），journal=%v",
			size, before.Size(), int64(crashDBBlob), globPaths(t, liveDB+"-journal"))

		pres := globPaths(t, filepath.Join(live.data, "backups", "pre-restore-*.tar.gz"))
		if len(pres) != 1 {
			t.Fatalf("pre-restore 归档 = %v，期望 1 个", pres)
		}
		restarted := New(live.data, live.registry, live.profiles)
		err = restarted.Restore(pres[0])
		if err != nil {
			// 下面两类失败都是既有护栏的预期行为，不是自动覆盖的缺口：
			//   a) "attempt to write a readonly database"：热日志需要回滚写，只读快照做不到；
			//   b) "cannot isolate damaged database while ... may be active"：旁路文件仍在原地，
			//      拒绝隔离该库（旁路文件可能含他人已提交数据，不能默认丢弃）。
			// 文档中的恢复步骤就是先手动把 sm.db 及其旁路文件整体移出，再显式恢复。
			if !requiresManualQuarantine(err) {
				t.Fatalf("显式恢复 pre-restore 归档失败: %v", err)
			}
			t.Logf("恢复被护栏拒绝（预期，转手动隔离步骤）: %v", err)
			quarantineDatabase(t, live.data)
			if err = restarted.Restore(pres[0]); err != nil {
				t.Fatalf("隔离损坏数据库后仍恢复失败: %v", err)
			}
		} else {
			t.Logf("恢复无需手动隔离：热日志未提交，被安全回滚后快照成功")
		}
		assertConsistent(t, live, "old", 1)
		// 恢复后的库必须可写，证明确实是可用的一致状态而非只读快照。
		db, err := sql.Open("sqlite", liveDB)
		must(t, err)
		defer db.Close()
		_, err = db.Exec("INSERT INTO marker VALUES (99)")
		must(t, err)
		return nil
	})
}

// TestRestoreRecoversTargetLeftMissingByCrash 确定性复现"被 SIGKILL 打断在
// rename(target→old) 与 rename(next→target) 之间"的落盘形态：目标文件缺失，而原件
// 还留在同目录的 .sm-restore-* 暂存目录里。显式恢复 pre-restore 归档必须补回目标，
// 且不会自动清理这些残留目录（清理必须是人工决定，见 docs/restore-crash.md）。
func TestRestoreRecoversTargetLeftMissingByCrash(t *testing.T) {
	t.Parallel()
	live := newCrashFixture(t)
	seedSkills(t, live.registry, "old", crashFiles)
	seedMarker(t, filepath.Join(live.data, "sm.db"), 3, 0)
	pre, err := live.m.Backup("pre-restore-fixture")
	must(t, err)

	gap := 7
	target := skillPathIn(live.registry, gap)
	original := contents(t, target)
	must(t, os.Remove(target))
	residue := filepath.Join(filepath.Dir(target), ".sm-restore-crash01")
	must(t, os.Mkdir(residue, 0755))
	must(t, os.WriteFile(filepath.Join(residue, "old"), original, 0644))
	must(t, os.WriteFile(filepath.Join(residue, "next"), []byte("next-007\n"), 0644))
	// 已处理过的条目：目标已是新内容，原件同样只留在残留目录里。
	must(t, os.WriteFile(skillPathIn(live.registry, 0), skillBody("new", 0), 0644))

	if _, err := live.m.Preview(pre); err != nil {
		t.Fatalf("pre-restore 归档应可预览: %v", err)
	}
	restarted := New(live.data, live.registry, live.profiles)
	if err := restarted.Restore(pre); err != nil {
		t.Fatalf("显式恢复失败: %v", err)
	}
	assertConsistent(t, live, "old", 3)
	if info, err := os.Stat(residue); err != nil || !info.IsDir() {
		t.Fatalf("恢复不应删除残留暂存目录: %v", err)
	}
}

// TestRestoreConvergesWhenReappliedToMixedState 确定性复现"多文件替换中途"的混合内容
// （部分新内容、部分旧内容、一个目标缺失且有残留暂存目录），再显式重跑同一个归档：
// 这是崩溃后的"前进"恢复路径，必须收敛到归档的完整状态。
func TestRestoreConvergesWhenReappliedToMixedState(t *testing.T) {
	t.Parallel()
	live := newCrashFixture(t)
	source := newCrashFixture(t)
	seedSkills(t, live.registry, "old", crashFiles)
	seedMarker(t, filepath.Join(live.data, "sm.db"), 1, 0)
	seedSkills(t, source.registry, "new", crashFiles)
	seedMarker(t, filepath.Join(source.data, "sm.db"), 2, 0)
	archive, err := source.m.Backup("restore-source")
	must(t, err)

	// 前一半已替换、后一半仍是旧内容，等价于替换中途被 SIGKILL。
	for i := 0; i < crashFiles/2; i++ {
		must(t, os.WriteFile(skillPathIn(live.registry, i), skillBody("new", i), 0644))
	}
	gap := crashFiles - 1
	target := skillPathIn(live.registry, gap)
	original := contents(t, target)
	must(t, os.Remove(target))
	residue := filepath.Join(filepath.Dir(target), ".sm-restore-crash02")
	must(t, os.Mkdir(residue, 0755))
	must(t, os.WriteFile(filepath.Join(residue, "old"), original, 0644))

	if got := scanSkills(live.registry, "new-"); got.matched != crashFiles/2 || got.missing != 1 {
		t.Fatalf("混合状态构造错误: %+v", got)
	}
	if err := live.m.Restore(archive); err != nil {
		t.Fatalf("重跑归档失败: %v", err)
	}
	assertConsistent(t, live, "new", 2)
	if info, err := os.Stat(residue); err != nil || !info.IsDir() {
		t.Fatalf("重跑归档不应删除残留暂存目录: %v", err)
	}
}

// --- 子进程控制 ---

func startChild(t *testing.T, root, mode, archive string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperCrashProcess$") //nolint:gosec // 测试自身二进制
	log := &bytes.Buffer{}
	cmd.Stdout = log
	cmd.Stderr = log
	cmd.Env = append(os.Environ(),
		crashModeEnv+"="+mode,
		crashRootEnv+"="+root,
		crashArchiveEnv+"="+archive,
	)
	must(t, cmd.Start())
	return cmd, log
}

func pollUntil(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(crashPoll)
	}
}

// freezeAndKill 先 SIGSTOP 冻结子进程（等待生效后磁盘状态稳定），再 SIGKILL，
// 并断言子进程确实是被 SIGKILL 终止的。
func freezeAndKill(t *testing.T, cmd *exec.Cmd, log *bytes.Buffer) {
	t.Helper()
	if err := cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		_ = cmd.Wait()
		t.Fatalf("冻结子进程失败: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		_ = cmd.Wait()
		t.Fatalf("SIGKILL 子进程失败: %v", err)
	}
	if waitErr := cmd.Wait(); waitErr == nil {
		t.Fatalf("子进程在被终止前已正常退出，崩溃窗口未命中")
	}
	status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("子进程未被 SIGKILL 终止: %v", cmd.ProcessState)
	}
}

func abortChild(cmd *exec.Cmd, log *bytes.Buffer) {
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if s := log.String(); s != "" {
		os.Stderr.WriteString("child log:\n" + s)
	}
}

// --- 夹具 ---

type crashFixture struct {
	root, data, registry, profiles string
	m                              *Manager
}

func newCrashFixture(t *testing.T) crashFixture {
	t.Helper()
	root := t.TempDir()
	f := crashFixture{
		root:     root,
		data:     filepath.Join(root, "data"),
		registry: filepath.Join(root, "registry"),
		profiles: filepath.Join(root, "profiles"),
	}
	for _, dir := range []string{f.data, f.registry, f.profiles} {
		must(t, os.MkdirAll(dir, 0755))
	}
	f.m = New(f.data, f.registry, f.profiles)
	return f
}

func skillPathIn(registry string, i int) string {
	return filepath.Join(registry, "skills", "global", fmt.Sprintf("skill-%03d", i), "SKILL.md")
}

func seedSkills(t *testing.T, registry, prefix string, count int) {
	t.Helper()
	for i := 0; i < count; i++ {
		path := skillPathIn(registry, i)
		must(t, os.MkdirAll(filepath.Dir(path), 0755))
		must(t, os.WriteFile(path, skillBody(prefix, i), 0644))
	}
}

// skillBody 生成首行带标记、其余为确定性伪随机内容（不可压缩，保证写盘耗时）。
func skillBody(prefix string, i int) []byte {
	header := fmt.Sprintf("%s-%03d\n", prefix, i)
	body := make([]byte, len(header)+crashFileLen)
	copy(body, header)
	fillPseudoRandom(body[len(header):], uint64(i)+1)
	return body
}

func fillPseudoRandom(buf []byte, seed uint64) {
	state := seed | 1
	for i := range buf {
		state ^= state << 13
		state ^= state >> 7
		state ^= state << 17
		buf[i] = byte(state)
	}
}

type skillScan struct{ matched, other, missing int }

func scanSkills(registry, newPrefix string) skillScan {
	var s skillScan
	want := []byte(newPrefix)
	for i := 0; i < crashFiles; i++ {
		data, err := os.ReadFile(skillPathIn(registry, i))
		switch {
		case os.IsNotExist(err):
			s.missing++
		case err != nil:
			s.other++
		case bytes.HasPrefix(data, want):
			s.matched++
		default:
			s.other++
		}
	}
	return s
}

func seedMarker(t *testing.T, path string, marker, blobBytes int) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	must(t, err)
	_, err = db.Exec("CREATE TABLE marker(n INTEGER); INSERT INTO marker VALUES (?)", marker)
	must(t, err)
	if blobBytes > 0 {
		blob := make([]byte, blobBytes)
		fillPseudoRandom(blob, 0x5eed)
		_, err = db.Exec("CREATE TABLE payload(b BLOB); INSERT INTO payload VALUES (?)", blob)
		must(t, err)
	}
	must(t, db.Close())
}

func dbMarker(path string) (int, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var n int
	err = db.QueryRow("SELECT n FROM marker").Scan(&n)
	return n, err
}

func quickCheck(path string) (string, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return "", err
	}
	defer db.Close()
	var result string
	err = db.QueryRow("PRAGMA quick_check").Scan(&result)
	return result, err
}

func assertConsistent(t *testing.T, live crashFixture, prefix string, marker int) {
	t.Helper()
	scan := scanSkills(live.registry, prefix+"-")
	if scan.matched != crashFiles || scan.missing != 0 || scan.other != 0 {
		t.Fatalf("注册表状态不一致: %+v，期望 %d 个 %q 文件", scan, crashFiles, prefix)
	}
	dbPath := filepath.Join(live.data, "sm.db")
	got, err := dbMarker(dbPath)
	if err != nil {
		t.Fatalf("读取 marker 失败: %v", err)
	}
	if got != marker {
		t.Fatalf("marker = %d，期望 %d", got, marker)
	}
	result, err := quickCheck(dbPath)
	if err != nil || result != "ok" {
		t.Fatalf("PRAGMA quick_check = %q (err=%v)", result, err)
	}
}

// requiresManualQuarantine 判定恢复失败是否属于"必须先人工隔离数据库文件"的护栏。
func requiresManualQuarantine(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "may be active") || strings.Contains(msg, "readonly database")
}

// quarantineDatabase 复现文档中的手动步骤：把损坏的 sm.db 及其旁路文件整体移出。
func quarantineDatabase(t *testing.T, dataDir string) {
	t.Helper()
	dir := filepath.Join(dataDir, "quarantine")
	must(t, os.MkdirAll(dir, 0755))
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		src := filepath.Join(dataDir, "sm.db"+suffix)
		if _, err := os.Lstat(src); os.IsNotExist(err) {
			continue
		}
		must(t, os.Rename(src, filepath.Join(dir, "sm.db"+suffix)))
	}
}

func globPaths(t *testing.T, pattern string) []string {
	t.Helper()
	matches, err := filepath.Glob(pattern)
	must(t, err)
	sort.Strings(matches)
	return matches
}

func fileHash(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	must(t, err)
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	must(t, err)
	return hex.EncodeToString(h.Sum(nil))
}
