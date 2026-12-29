package history

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/woyin/skills-manager/internal/lockfile"
)

// seed writes one snapshot per content string and returns IDs newest first.
func seed(t *testing.T, data, name string, contents ...string) []string {
	t.Helper()
	src := t.TempDir()
	for _, c := range contents {
		if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte(c), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Save(data, name, src); err != nil {
			t.Fatal(err)
		}
		// Saves land within the same second; keep mtimes strictly increasing so
		// "newest" is deterministic.
		time.Sleep(2 * time.Millisecond)
	}
	versions, err := List(data, name)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(versions))
	for _, v := range versions {
		ids = append(ids, v.ID)
	}
	return ids
}

func TestRetentionConfig(t *testing.T) {
	data := t.TempDir()
	got, err := LoadRetention(data)
	if err != nil || got.Automatic || got.MaxVersions != 0 || got.MaxBytes != 0 {
		t.Fatalf("defaults = %+v, %v", got, err)
	}
	want := Retention{Automatic: true, MaxVersions: 3, MaxBytes: 4096}
	if err := SaveRetention(data, want); err != nil {
		t.Fatal(err)
	}
	if got, err = LoadRetention(data); err != nil || got != want {
		t.Fatalf("round trip = %+v, %v", got, err)
	}
	if err := SaveRetention(data, Retention{MaxVersions: -1}); err == nil {
		t.Fatal("negative version limit accepted")
	}
	if err := SaveRetention(data, Retention{MaxBytes: -1}); err == nil {
		t.Fatal("negative byte limit accepted")
	}
	if err := os.WriteFile(RetentionPath(data), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRetention(data); err == nil {
		t.Fatal("corrupt config accepted")
	}
	if _, err := Prune(data, nil, Retention{MaxVersions: -1}, false); err == nil {
		t.Fatal("negative limit passed to Prune")
	}
}

func TestPrunePreviewsThenApplies(t *testing.T) {
	data := t.TempDir()
	ids := seed(t, data, "demo", "v1", "v2", "v3", "v4", "v5")
	report, err := Prune(data, []string{"demo"}, Retention{MaxVersions: 2}, false)
	if err != nil {
		t.Fatal(err)
	}
	if report.Removed != 0 || report.Kept != 2 || len(report.Entries) != 3 {
		t.Fatalf("preview report = %+v", report)
	}
	for _, e := range report.Entries {
		if e.Reason != ReasonCount || e.Skill != "demo" || e.Bytes <= 0 {
			t.Fatalf("entry = %+v", e)
		}
	}
	if versions, _ := List(data, "demo"); len(versions) != 5 {
		t.Fatalf("preview deleted %d snapshot(s)", 5-len(versions))
	}
	if _, err := Resolve(data, "demo", ids[0]); err != nil {
		t.Fatalf("newest rollback point unprotected: %v", err)
	}

	report, err = Prune(data, nil, Retention{MaxVersions: 2}, true)
	if err != nil {
		t.Fatal(err)
	}
	if report.Removed != 3 || report.Freed <= 0 {
		t.Fatalf("apply report = %+v", report)
	}
	left, err := List(data, "demo")
	if err != nil || len(left) != 2 || left[0].ID != ids[0] || left[1].ID != ids[1] {
		t.Fatalf("after apply = %+v, %v", left, err)
	}
	// Second run has nothing to do: limits already satisfied.
	report, err = Prune(data, nil, Retention{MaxVersions: 2}, true)
	if err != nil || report.Removed != 0 || len(report.Entries) != 0 {
		t.Fatalf("idempotent run = %+v, %v", report, err)
	}
}

func TestPruneKeepsDuplicateFreeCounting(t *testing.T) {
	data := t.TempDir()
	ids := seed(t, data, "demo", "same")
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("same"), 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if id, err := Save(data, "demo", src); err != nil || id != ids[0] {
			t.Fatalf("repeat save = %s, %v", id, err)
		}
	}
	report, err := Prune(data, []string{"demo"}, Retention{MaxVersions: 1}, true)
	if err != nil {
		t.Fatal(err)
	}
	if report.Removed != 0 || report.Kept != 1 || len(report.Entries) != 0 {
		t.Fatalf("duplicate report = %+v", report)
	}
	if versions, _ := List(data, "demo"); len(versions) != 1 {
		t.Fatalf("duplicates created snapshots: %d", len(versions))
	}
}

func TestPruneCapacityKeepsNewest(t *testing.T) {
	data := t.TempDir()
	ids := seed(t, data, "demo", "one", "two", "three")
	report, err := Prune(data, []string{"demo"}, Retention{MaxBytes: 1}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Entries) != 2 || report.Removed != 2 || report.Kept != 1 {
		t.Fatalf("capacity report = %+v", report)
	}
	for _, e := range report.Entries {
		if e.Reason != ReasonSize {
			t.Fatalf("reason = %q", e.Reason)
		}
	}
	left, err := List(data, "demo")
	if err != nil || len(left) != 1 || left[0].ID != ids[0] {
		t.Fatalf("capacity kept = %+v, %v", left, err)
	}
}

func TestPruneLegacySnapshotIsVerifiedAndKeptNewest(t *testing.T) {
	data := t.TempDir()
	seed(t, data, "demo", "current")
	dir := filepath.Join(data, "history", "demo")
	legacy := filepath.Join(dir, "legacy")
	if err := os.MkdirAll(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "SKILL.md"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	id, err := lockfile.ComputeHash(legacy)
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, id)
	if err = os.Rename(legacy, dest); err != nil {
		t.Fatal(err)
	}
	report, err := Prune(data, []string{"demo"}, Retention{MaxVersions: 1}, true)
	if err != nil {
		t.Fatal(err)
	}
	if report.Removed != 1 || report.Skipped != 0 {
		t.Fatalf("legacy report = %+v", report)
	}
	if _, err := Resolve(data, "demo", id); err != nil {
		t.Fatalf("legacy rollback point lost: %v", err)
	}
}

func TestPruneSkipsTamperedAndLinkedEntries(t *testing.T) {
	data, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	ids := seed(t, data, "demo", "a", "b", "c")
	dir := filepath.Join(data, "history", "demo")
	if err := os.WriteFile(filepath.Join(dir, ids[1], "SKILL.md"), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	report, err := Prune(data, []string{"demo"}, Retention{MaxVersions: 1}, true)
	if err != nil {
		t.Fatal(err)
	}
	if report.Removed != 1 || len(report.Entries) != 1 || report.Entries[0].ID != ids[2] {
		t.Fatalf("unsafe report = %+v", report)
	}
	// 符号链接条目不会被 List 收录，因此从不进入删除计划；被篡改的快照计入 skipped 并保留。
	if report.Skipped != 1 {
		t.Fatalf("skipped = %d, want 1", report.Skipped)
	}
	for _, p := range []string{filepath.Join(dir, ids[0]), filepath.Join(dir, ids[1]), link, filepath.Join(outside, "keep.txt")} {
		if _, err := os.Lstat(p); err != nil {
			t.Fatalf("%s removed: %v", p, err)
		}
	}
}

func TestPruneReportIsJSONSerialisable(t *testing.T) {
	data := t.TempDir()
	seed(t, data, "demo", "a", "b")
	report, err := Prune(data, nil, Retention{MaxVersions: 1}, false)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var back PruneReport
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Entries) != 1 || back.Kept != 1 || back.Skills != 1 {
		t.Fatalf("json round trip = %+v", back)
	}
}

func TestPruneAllSkills(t *testing.T) {
	data := t.TempDir()
	seed(t, data, "alpha", "a1", "a2")
	seed(t, data, "beta", "b1", "b2")
	report, err := Prune(data, nil, Retention{MaxVersions: 1}, true)
	if err != nil {
		t.Fatal(err)
	}
	if report.Skills != 2 || report.Removed != 2 || report.Kept != 2 {
		t.Fatalf("all skills report = %+v", report)
	}
	for _, name := range []string{"alpha", "beta"} {
		if versions, _ := List(data, name); len(versions) != 1 {
			t.Fatalf("%s kept %d", name, len(versions))
		}
	}
}

func TestPruneProtectsResavedSnapshot(t *testing.T) {
	data := t.TempDir()
	seed(t, data, "demo", "a", "b", "c")
	// 重新保存最旧内容：内容寻址命中已有快照，但最近保存的回滚点不能按旧时间被删。
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	id, err := Save(data, "demo", src)
	if err != nil {
		t.Fatal(err)
	}
	versions, err := List(data, "demo")
	if err != nil || len(versions) != 3 || versions[0].ID != id {
		t.Fatalf("resaved snapshot is not newest: %+v, %v", versions, err)
	}
	report, err := Prune(data, []string{"demo"}, Retention{MaxVersions: 1}, true)
	if err != nil {
		t.Fatal(err)
	}
	if report.Removed != 2 {
		t.Fatalf("report = %+v", report)
	}
	if _, err := Resolve(data, "demo", id); err != nil {
		t.Fatalf("newest rollback point removed: %v", err)
	}
}

func TestPruneRefusesLinkedHistoryRoots(t *testing.T) {
	data, outside := t.TempDir(), t.TempDir()
	outsideSkill := filepath.Join(outside, "demo")
	if err := os.MkdirAll(outsideSkill, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideSkill, "SKILL.md"), []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Save(outside, "demo", outsideSkill); err != nil {
		t.Fatal(err)
	}
	victim, err := List(outside, "demo")
	if err != nil || len(victim) != 1 {
		t.Fatal(victim, err)
	}

	// 1) data/history 指向外部目录：整根不可跟随。
	if err := os.Symlink(filepath.Join(outside, "history"), filepath.Join(data, "history")); err != nil {
		t.Fatal(err)
	}
	if _, err := Prune(data, nil, Retention{MaxVersions: 1}, true); err == nil {
		t.Fatal("linked history root accepted")
	}
	if _, err := os.Stat(filepath.Join(outside, "history", "demo", victim[0].ID, "SKILL.md")); err != nil {
		t.Fatalf("linked root content removed: %v", err)
	}

	// 2) data/history/demo 指向外部技能目录：单技能跳过，不删任何东西。
	data2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(data2, "history"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "history", "demo"), filepath.Join(data2, "history", "demo")); err != nil {
		t.Fatal(err)
	}
	report, err := Prune(data2, []string{"demo"}, Retention{MaxVersions: 1}, true)
	if err != nil || report.Skills != 0 || report.Removed != 0 {
		t.Fatalf("linked skill report = %+v, %v", report, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "history", "demo", victim[0].ID, "SKILL.md")); err != nil {
		t.Fatalf("linked skill content removed: %v", err)
	}
}

func TestPruneEmptyNameListMeansAllSkills(t *testing.T) {
	data := t.TempDir()
	seed(t, data, "alpha", "a1", "a2")
	seed(t, data, "beta", "b1", "b2")
	report, err := Prune(data, []string{}, Retention{MaxVersions: 1}, false)
	if err != nil {
		t.Fatal(err)
	}
	if report.Skills != 2 || report.Kept != 2 || len(report.Entries) != 2 {
		t.Fatalf("empty list report = %+v", report)
	}
}

// TestPruneExplicitNamesStillRejectLinkedHistoryRoot 锁定：显式传 names 时
// 必须先校验历史根。<data>/history 指向外部目录时，只处理“全部技能”的分支
// 会让显式名字绕开保护（自动清理与 sm prune <skill> --apply 都走显式名字）。
func TestPruneExplicitNamesStillRejectLinkedHistoryRoot(t *testing.T) {
	outside, data := t.TempDir(), t.TempDir()
	outsideSkill := filepath.Join(outside, "demo")
	if err := os.MkdirAll(outsideSkill, 0700); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"outside-1", "outside-2"} {
		if err := os.WriteFile(filepath.Join(outsideSkill, "SKILL.md"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Save(outside, "demo", outsideSkill); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(outside, "history"), filepath.Join(data, "history")); err != nil {
		t.Fatal(err)
	}

	report, err := Prune(data, []string{"demo"}, Retention{MaxVersions: 1}, true)
	if err == nil {
		t.Fatalf("explicit names accepted linked history root: %+v", report)
	}
	after, lerr := List(outside, "demo")
	if lerr != nil || len(after) != 2 {
		t.Fatalf("linked root content removed: %d snapshot(s), %v", len(after), lerr)
	}
}

// TestStampSavedFallsBackToSecondStep 锁定时间戳取整时的回退：低精度文件系统
// 会把纳秒级增量抹平，stampSaved 必须读回确认，并用秒级步长让刚保存的快照
// 仍然严格最新（而不是留在并列里靠清理兜底）。
func TestStampSavedFallsBackToSecondStep(t *testing.T) {
	data := t.TempDir()
	ids := seed(t, data, "demo", "a")
	dir := filepath.Join(data, "history", "demo")

	orig := snapshotChtimes
	snapshotChtimes = func(name string, atime, mtime time.Time) error {
		truncated := mtime.Truncate(time.Second) // 模拟 1 秒精度：抹掉纳秒增量。
		return os.Chtimes(name, truncated, truncated)
	}
	t.Cleanup(func() { snapshotChtimes = orig })

	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("b"), 0600); err != nil {
		t.Fatal(err)
	}
	saved, err := Save(data, "demo", src)
	if err != nil {
		t.Fatal(err)
	}
	if saved == ids[0] {
		t.Fatal("expected a fresh snapshot")
	}
	info, err := os.Lstat(filepath.Join(dir, saved))
	if err != nil {
		t.Fatal(err)
	}
	oldInfo, err := os.Lstat(filepath.Join(dir, ids[0]))
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().After(oldInfo.ModTime()) {
		t.Fatalf("stamped %v not after previous %v (no second-step retry)", info.ModTime(), oldInfo.ModTime())
	}
	versions, err := List(data, "demo")
	if err != nil || len(versions) == 0 || versions[0].ID != saved {
		t.Fatalf("List = %+v, %v (saved %s)", versions, err, saved)
	}
}

// TestSaveStampsJustSavedAsNewest 锁定：即使旧快照的保存时间在将来（时钟回拨、
// 粗粒度时间戳取整），刚保存的快照也必须成为 List 第一项；若文件系统连
// 严格递增都给不出，清理仍必须保住并列最新的整组，绝不删刚保存的回滚点。
func TestSaveStampsJustSavedAsNewest(t *testing.T) {
	data := t.TempDir()
	ids := seed(t, data, "demo", "a", "b")
	dir := filepath.Join(data, "history", "demo")
	// 模拟被取整到秒、且时钟偏快的旧快照时间戳。
	future := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(filepath.Join(dir, ids[0]), future, future); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("c"), 0600); err != nil {
		t.Fatal(err)
	}
	saved, err := Save(data, "demo", src)
	if err != nil {
		t.Fatal(err)
	}
	versions, err := List(data, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) == 0 || versions[0].ID != saved {
		t.Fatalf("just-saved snapshot is not newest: %+v (saved %s)", versions, saved)
	}

	report, err := Prune(data, []string{"demo"}, Retention{MaxVersions: 1}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(data, "demo", saved); err != nil {
		t.Fatalf("just-saved rollback point removed (%+v): %v", report, err)
	}
	if report.Removed > len(versions)-1 {
		t.Fatalf("report = %+v", report)
	}
}

// TestPruneKeepsTiedLatestRollbackPoint 锁定：并列保存时间时，“刚保存的回滚点”
// 不能被删。Save 必须给出严格更新的保存时间，Prune 在仍有并列时保留整组最新。
func TestPruneKeepsTiedLatestRollbackPoint(t *testing.T) {
	data := t.TempDir()
	ids := seed(t, data, "demo", "a", "b")
	if len(ids) != 2 {
		t.Fatalf("seeded %d snapshot(s)", len(ids))
	}
	dir := filepath.Join(data, "history", "demo")
	// 模拟粗粒度时间戳：两个快照并列最新。
	tie := time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, id := range ids {
		if err := os.Chtimes(filepath.Join(dir, id), tie, tie); err != nil {
			t.Fatal(err)
		}
	}
	report, err := Prune(data, []string{"demo"}, Retention{MaxVersions: 1}, true)
	if err != nil {
		t.Fatal(err)
	}
	if report.Removed != 0 || report.Kept != 2 {
		t.Fatalf("tied rollback point pruned: %+v", report)
	}

	// 重新保存旧内容（模拟回滚把它刷新为最新）：现在它应成为唯一最新快照，
	// 清理才能安全删掉并列之外的其它快照。
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	if saved, err := Save(data, "demo", src); err != nil || saved != ids[1] {
		t.Fatalf("save = %q, %v (oldest %q)", saved, err, ids[1])
	}
	report, err = Prune(data, []string{"demo"}, Retention{MaxVersions: 1}, true)
	if err != nil {
		t.Fatal(err)
	}
	if report.Removed != 1 {
		t.Fatalf("report = %+v", report)
	}
	if _, err := Resolve(data, "demo", ids[1]); err != nil {
		t.Fatalf("just-saved rollback point removed: %v", err)
	}
}

func BenchmarkHistoryPrune(b *testing.B) {
	data, src := b.TempDir(), b.TempDir()
	payload := bytes.Repeat([]byte("x"), 4<<10)
	for i := 0; i < 12; i++ {
		body := append(append([]byte{}, payload...), byte('a'+i))
		if err := os.WriteFile(filepath.Join(src, "SKILL.md"), body, 0600); err != nil {
			b.Fatal(err)
		}
		if _, err := Save(data, "demo", src); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Prune(data, []string{"demo"}, Retention{MaxVersions: 6}, false); err != nil {
			b.Fatal(err)
		}
	}
}
