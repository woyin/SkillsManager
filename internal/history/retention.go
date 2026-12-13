// retention.go 定义历史快照的用户保留策略与清理计划。
//
// 语义：
//   - 配置位于 <data>/history-retention.json，缺省即“不自动清理、不限数量/容量”；
//   - 每个技能独立计算：最新快照（最近可回滚点）永远保留，不受任何上限影响；
//   - “最新”按最近一次保存时间判定：Save 命中已有快照时刷新其时间戳，
//     因此刚写入的回滚点不会被按旧 mtime 当作旧快照删除；
//   - 保存时间仍然并列最新（粗粒度时间戳、时钟回拨）时整组并列保留：
//     仅凭 mtime 无法分辨哪一个是刚保存的回滚点，宁可少删；
//   - 历史根与技能目录的符号链接校验与 names 无关：显式指定技能名
//     也不能穿过链接删除外部快照；
//   - 计划按“数量上限 → 容量上限”判定，apply=false 只出计划不落盘；
//   - 校验通过（含旧版 ID）才可能删除；损坏、非法条目一律保留并计入 skipped；
//   - 历史根、技能目录与快照目录都必须是真实目录，符号链接一律不跟随、不删除。
//
// Pos: 存储层-历史快照保留与清理
package history

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/woyin/skills-manager/internal/registry"
)

// 清理原因。
const (
	ReasonCount = "count"
	ReasonSize  = "size"
)

// Retention 是用户可编辑的历史保留策略。0 表示不限；Automatic 默认关闭。
type Retention struct {
	Automatic   bool  `json:"automatic"`
	MaxVersions int   `json:"maxVersions"`
	MaxBytes    int64 `json:"maxBytes"`
}

// RetentionPath 返回保留策略配置文件路径。配置放在历史根之外，
// 避免与技能目录重名（例如名为 config.json 的技能）。
func RetentionPath(data string) string {
	return filepath.Join(data, "history-retention.json")
}

func (r Retention) validate() error {
	if r.MaxVersions < 0 {
		return fmt.Errorf("history maxVersions must be >= 0, got %d", r.MaxVersions)
	}
	if r.MaxBytes < 0 {
		return fmt.Errorf("history maxBytes must be >= 0, got %d", r.MaxBytes)
	}
	return nil
}

// LoadRetention 读取保留策略；文件不存在返回零值（不自动清理、不限）。
func LoadRetention(data string) (Retention, error) {
	var r Retention
	raw, err := os.ReadFile(RetentionPath(data))
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return r, fmt.Errorf("parse %s: %w", RetentionPath(data), err)
	}
	return r, r.validate()
}

// SaveRetention 原子写入保留策略（0600）。
func SaveRetention(data string, r Retention) error {
	if err := r.validate(); err != nil {
		return err
	}
	dir := filepath.Dir(RetentionPath(data))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".retention-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), RetentionPath(data))
}

// PruneEntry 描述一个计划删除的快照。
type PruneEntry struct {
	Skill  string    `json:"skill"`
	ID     string    `json:"id"`
	Saved  time.Time `json:"saved"`
	Bytes  int64     `json:"bytes"`
	Reason string    `json:"reason"`
}

// PruneReport 汇总一次清理计划（apply=false 时即预览结果）。
type PruneReport struct {
	Skills  int          `json:"skills"`
	Kept    int          `json:"kept"`
	Skipped int          `json:"skipped"`
	Removed int          `json:"removed"`
	Freed   int64        `json:"freed"`
	Entries []PruneEntry `json:"entries"`
}

// Prune 按策略为每个技能生成清理计划；apply=true 时才删除。
// names 为 nil 时处理 <data>/history 下的全部技能。
func Prune(data string, names []string, r Retention, apply bool) (PruneReport, error) {
	report := PruneReport{Entries: []PruneEntry{}}
	if err := r.validate(); err != nil {
		return report, err
	}
	// 历史根校验与 names 无关：显式名字同样不能穿过符号链接的历史根，
	// 否则 sm prune <skill> --apply 与自动清理会删除外部目录里的快照。
	if _, _, err := historyRoot(data); err != nil {
		return report, err
	}
	// 空列表（如 CLI 无位置参数）等同于“全部技能”，nil 亦同。
	if len(names) == 0 {
		listed, err := listSkills(data)
		if err != nil {
			return report, err
		}
		names = listed
	}
	var errs []error
	for _, name := range names {
		exists, err := pruneSkill(data, name, r, apply, &report)
		if exists {
			report.Skills++
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return report, errors.Join(errs...)
}

// pruneSkill 处理单个技能，返回其历史目录是否存在。
func pruneSkill(data, name string, r Retention, apply bool, report *PruneReport) (bool, error) {
	dir, err := root(data, name)
	if err != nil {
		return false, err
	}
	if !isRealDir(dir) {
		return false, nil
	}
	versions, err := List(data, name)
	if err != nil {
		return true, err
	}
	// 并列最新的整组都视为回滚点：时间戳相同则无法分辨谁刚被保存。
	var latestSaved time.Time
	if len(versions) > 0 {
		latestSaved = versions[0].Saved
	}
	kept, keptBytes := 0, int64(0)
	var errs []error
	for _, v := range versions {
		path := filepath.Join(dir, v.ID)
		if !isRealDir(path) {
			report.Skipped++
			continue
		}
		// 只删除可校验的快照；旧版 ID 由 Verify 走兼容校验，
		// 被篡改或无法读取的快照保留（无法确认内容就不能删）。
		if err := Verify(path, v.ID); err != nil {
			report.Skipped++
			continue
		}
		size := dirSize(path)
		reason := ""
		if !v.Saved.Equal(latestSaved) { // 最新（含并列最新）是最近可回滚点，永远保留。
			switch {
			case r.MaxVersions > 0 && kept >= r.MaxVersions:
				reason = ReasonCount
			case r.MaxBytes > 0 && kept > 0 && keptBytes+size > r.MaxBytes:
				reason = ReasonSize
			}
		}
		if reason == "" {
			kept++
			keptBytes += size
			report.Kept++
			continue
		}
		report.Entries = append(report.Entries, PruneEntry{Skill: name, ID: v.ID, Saved: v.Saved, Bytes: size, Reason: reason})
		if !apply {
			continue
		}
		if err := removeSnapshot(dir, v.ID); err != nil {
			report.Entries = report.Entries[:len(report.Entries)-1]
			report.Skipped++
			errs = append(errs, err)
			continue
		}
		report.Removed++
		report.Freed += size
	}
	return true, errors.Join(errs...)
}

// isRealDir 报告路径是非符号链接的目录。
func isRealDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

// historyRoot 返回 <data>/history 并校验它不是符号链接；exists 报告其是否存在。
// 校验必须先于任何按名字的遍历，否则显式技能名会绕过历史根保护。
func historyRoot(data string) (path string, exists bool, err error) {
	base := filepath.Join(data, "history")
	if _, err := os.Lstat(base); errors.Is(err, os.ErrNotExist) {
		return base, false, nil
	} else if err != nil {
		return "", false, err
	}
	if !isRealDir(base) {
		return "", false, fmt.Errorf("history root %s is not a directory", base)
	}
	return base, true, nil
}

// listSkills 列出 <data>/history 下可作为历史根目录的技能名。
func listSkills(data string) ([]string, error) {
	base, exists, err := historyRoot(data)
	if err != nil || !exists {
		return nil, err
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || name == "" || name[0] == '.' {
			continue
		}
		if err := registry.ValidateSkillName(name); err != nil {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// dirSize 统计快照占用字节；符号链接按条目本身计，不跟随目标。
func dirSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			total += info.Size()
			return nil
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

// removeSnapshot 删除快照目录；拒绝符号链接与越界路径。
func removeSnapshot(dir, id string) error {
	if !validID(id) {
		return fmt.Errorf("invalid snapshot ID %q", id)
	}
	path := filepath.Join(dir, id)
	if !isRealDir(path) {
		return fmt.Errorf("refusing to remove non-directory snapshot %s", path)
	}
	if rel, err := filepath.Rel(dir, path); err != nil || rel != id {
		return fmt.Errorf("refusing to remove %s outside %s", path, dir)
	}
	return os.RemoveAll(path)
}
