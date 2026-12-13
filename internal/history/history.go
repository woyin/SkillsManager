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

// Hash records link text only after resolving it within the skill root.
func Hash(dir string) (string, error) {
	h := sha256.New()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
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
		return nil
	})
	if err != nil {
		return "", err
	}
	if info, e := os.Stat(filepath.Join(dir, "SKILL.md")); e != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("missing SKILL.md in %s", dir)
	}
	return "v2-" + hex.EncodeToString(h.Sum(nil)), nil
}
func Save(data, name, src string) (string, error) {
	dir, err := root(data, name)
	if err != nil {
		return "", err
	}
	id, err := Hash(src)
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, id)
	if _, e := os.Lstat(dest); e == nil {
		_, err = Resolve(data, name, id)
		if err == nil {
			// 命中已有快照：刷新时间戳记录“最近保存”，清理时据此保护回滚点。
			now := time.Now()
			if terr := os.Chtimes(dest, now, now); terr != nil {
				return id, fmt.Errorf("refreshing snapshot timestamp: %w", terr)
			}
		}
		return id, err
	}
	stage, err := os.MkdirTemp(dir, ".snapshot-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	if err = os.CopyFS(stage, os.DirFS(src)); err != nil {
		return "", err
	}
	if err = Verify(stage, id); err != nil {
		return "", err
	}
	return id, os.Rename(stage, dest)
}
func Verify(dir, id string) error {
	actual, err := Hash(dir)
	if err != nil {
		return err
	}
	// Existing unprefixed snapshots predate directory and permission tracking.
	if !strings.HasPrefix(id, "v2-") {
		actual, err = lockfile.ComputeHash(dir)
		if err != nil {
			return err
		}
	}
	if id != actual {
		return fmt.Errorf("snapshot content differs from %s", id)
	}
	return nil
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
