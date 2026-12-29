// Package history stores immutable, content-addressed Registry skill snapshots.
package history

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/woyin/skills-manager/internal/lockfile"
	"github.com/woyin/skills-manager/internal/registry"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type Version struct {
	ID     string    `json:"id"`
	Saved  time.Time `json:"saved"`
	Source string    `json:"source,omitempty"`
	Commit string    `json:"commit,omitempty"`
}

func root(data, name string) (string, error) {
	if err := registry.ValidateSkillName(name); err != nil {
		return "", err
	}
	return filepath.Join(data, "history", name), nil
}
func validID(id string) bool {
	id = strings.TrimPrefix(id, "v2-")
	if len(id) != 64 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}
func List(data, name string) ([]Version, error) {
	dir, err := root(data, name)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	versions := []Version{}
	for _, e := range entries {
		if !e.IsDir() || !validID(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return nil, err
		}
		o := registry.New(dir).ReadOrigin(filepath.Join(dir, e.Name())).Origin
		versions = append(versions, Version{ID: e.Name(), Saved: info.ModTime(), Source: o.Source, Commit: o.Commit})
	}
	// 同一时间戳时按 ID 排序，保证 List 结果稳定可复现。
	sort.Slice(versions, func(i, j int) bool {
		if versions[i].Saved.Equal(versions[j].Saved) {
			return versions[i].ID > versions[j].ID
		}
		return versions[i].Saved.After(versions[j].Saved)
	})
	return versions, nil
}

// hashAndSize hashes dir exactly like Hash and, in the same traversal, totals
// the bytes of regular files and symlink entries (never following links).
func hashAndSize(dir string) (id string, size int64, err error) {
	h := sha256.New()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", 0, err
	}
	defer root.Close()
	err = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			fmt.Fprintf(h, "dir %q\n", rel)
			if d.Name() == ".git" {
				return fmt.Errorf("Git checkouts require Git history: %s", p)
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 && rel != "." {
			target, err := root.Readlink(rel)
			if err != nil {
				return err
			}
			if _, err = root.Stat(rel); err != nil {
				return fmt.Errorf("unresolved skill link %s: %w", rel, err)
			}
			if info, ierr := d.Info(); ierr == nil {
				size += info.Size()
			}
			fmt.Fprintf(h, "link %q %q\n", rel, target)
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("unsupported history entry: %s", p)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		// CopyFS preserves executable bits but derives read/write permissions from the local umask.
		fmt.Fprintf(h, "file %q %o %d\n", rel, info.Mode().Perm()&0111, info.Size())
		n, err := io.Copy(h, f)
		if err != nil {
			return err
		}
		if n != info.Size() {
			return fmt.Errorf("file changed while hashing %s", p)
		}
		size += info.Size()
		return nil
	})
	if err != nil {
		return "", 0, err
	}
	if info, e := os.Stat(filepath.Join(dir, "SKILL.md")); e != nil || !info.Mode().IsRegular() {
		return "", 0, fmt.Errorf("missing SKILL.md in %s", dir)
	}
	return "v2-" + hex.EncodeToString(h.Sum(nil)), size, nil
}

// Hash records link text only after resolving it within the skill root.
func Hash(dir string) (string, error) {
	id, _, err := hashAndSize(dir)
	return id, err
}

func Save(data, name, src string) (string, error) {
	dir, err := root(data, name)
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(dir, ".snapshot-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	// 单次遍历取内容哈希并流式拷贝：哈希的是写入新快照的同一份字节，
	// 无需拷贝后再重读整棵树校验一次；写入/大小错误会中止并丢弃暂存目录。
	id, err := stageSnapshot(stage, src)
	if err != nil {
		return "", err
	}
	dest := filepath.Join(dir, id)
	if _, e := os.Lstat(dest); e == nil {
		_, err = Resolve(data, name, id)
		if err == nil {
			// 命中已有快照：刷新时间戳记录“最近保存”，清理时据此保护回滚点。
			if terr := stampSaved(dir, id); terr != nil {
				return id, fmt.Errorf("refreshing snapshot timestamp: %w", terr)
			}
		}
		return id, err
	}
	if err = os.Rename(stage, dest); err != nil {
		return "", err
	}
	if err = stampSaved(dir, id); err != nil {
		return id, fmt.Errorf("stamping snapshot timestamp: %w", err)
	}
	return id, nil
}

// stageSnapshot copies src into stage in a single traversal, computing the same
// v2 content hash as Hash while writing each file: the bytes that land in the
// snapshot are exactly the bytes hashed, without a post-copy re-read pass.
func stageSnapshot(stage, src string) (string, error) {
	h := sha256.New()
	root, err := os.OpenRoot(src)
	if err != nil {
		return "", err
	}
	defer root.Close()
	err = filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		dst := filepath.Join(stage, rel)
		if d.IsDir() {
			fmt.Fprintf(h, "dir %q\n", rel)
			if d.Name() == ".git" {
				return fmt.Errorf("Git checkouts require Git history: %s", p)
			}
			return os.MkdirAll(dst, 0700)
		}
		if d.Type()&os.ModeSymlink != 0 && rel != "." {
			target, err := root.Readlink(rel)
			if err != nil {
				return err
			}
			if _, err = root.Stat(rel); err != nil {
				return fmt.Errorf("unresolved skill link %s: %w", rel, err)
			}
			fmt.Fprintf(h, "link %q %q\n", rel, target)
			return os.Symlink(target, dst)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("unsupported history entry: %s", p)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		fmt.Fprintf(h, "file %q %o %d\n", rel, info.Mode().Perm()&0111, info.Size())
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			return err
		}
		n, err := io.Copy(io.MultiWriter(h, out), f)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		if n != info.Size() {
			return fmt.Errorf("file changed while hashing %s", p)
		}
		// 保留可执行位；Hash 只比较权限的 &0111，其余位由本地 umask 风格决定。
		return os.Chmod(dst, info.Mode().Perm())
	})
	if err != nil {
		return "", err
	}
	if info, e := os.Stat(filepath.Join(src, "SKILL.md")); e != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("missing SKILL.md in %s", src)
	}
	return "v2-" + hex.EncodeToString(h.Sum(nil)), nil
}

// snapshotChtimes 是 stampSaved 写时间的实现点：测试用它模拟低精度文件系统
// 对时间戳的向下取整，默认即 os.Chtimes。
var snapshotChtimes = os.Chtimes

// stampSaved 把快照的保存时间置为严格晚于同技能其它快照的时刻，使刚保存的
// 回滚点成为 List 的第一项。目录 mtime 精度有限：粗粒度文件系统会把写入的
// 时间戳取整（HFS+ 1s、FAT 2s），纳秒级增量可能被抹平后重新与旧快照并列。
// 因此写完立即读回校验，被取整就退到更粗的步长重试；若文件系统连秒级都
// 做不到，保留已落盘的最佳值并返回成功——清理侧以“并列最新整组保留”兜底，
// 宁可少删也不会误删刚保存的回滚点，绝不因为时间戳精度让 Save 失败。
func stampSaved(dir, id string) error {
	path := filepath.Join(dir, id)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	newest := time.Time{}
	for _, e := range entries {
		if !e.IsDir() || !validID(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	stamp := time.Now()
	if !stamp.After(newest) {
		stamp = newest
	}
	for _, step := range []time.Duration{time.Nanosecond, time.Second, 2 * time.Second} {
		stamp = stamp.Add(step)
		if err = snapshotChtimes(path, stamp, stamp); err != nil {
			return err
		}
		info, lerr := os.Lstat(path)
		if lerr != nil {
			return lerr
		}
		if info.ModTime().After(newest) {
			return nil
		}
		// 取整吃掉了增量：以实际落盘值为基准，换更粗的步长再试。
		stamp = info.ModTime()
	}
	return nil
}

// verifyAndSize checks that dir matches id and returns the snapshot byte size,
// computing hash and size in the same traversal.
func verifyAndSize(dir, id string) (int64, error) {
	actual, size, err := hashAndSize(dir)
	if err != nil {
		return 0, err
	}
	// Existing unprefixed snapshots predate directory and permission tracking.
	if !strings.HasPrefix(id, "v2-") {
		actual, err = lockfile.ComputeHash(dir)
		if err != nil {
			return 0, err
		}
	}
	if id != actual {
		return 0, fmt.Errorf("snapshot content differs from %s", id)
	}
	return size, nil
}

func Verify(dir, id string) error {
	_, err := verifyAndSize(dir, id)
	return err
}

func Resolve(data, name, id string) (string, error) {
	dir, err := root(data, name)
	if err != nil {
		return "", err
	}
	if !validID(id) {
		return "", fmt.Errorf("invalid snapshot ID %q", id)
	}
	path := filepath.Join(dir, id)
	return path, Verify(path, id)
}
