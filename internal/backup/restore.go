package backup

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type restoreEntry struct {
	source, target string
	mode           os.FileMode
}
type restorePlan struct {
	files    []restoreEntry
	database *restoreEntry
	buf      []byte
}

// Preview validates all archive entries, including SQLite, without touching live files.
func (m *Manager) Preview(path string) ([]string, error) {
	dir, err := os.MkdirTemp("", "sm-preview-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	p, err := m.stageRestore(path, dir)
	if err != nil {
		return nil, err
	}
	paths := []string{}
	for _, file := range p.files {
		paths = append(paths, file.target)
	}
	if d := p.database; d != nil {
		if err = copyDatabase(d.source, filepath.Join(dir, "check.db")); err != nil {
			return nil, err
		}
		paths = append(paths, d.target)
	}
	return paths, nil
}

// Restore validates the stream before replacing files. The database commits last.
func (m *Manager) Restore(archivePath string) error {
	stage, err := os.MkdirTemp("", "sm-restore-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	plan, err := m.stageRestore(archivePath, stage)
	if err != nil {
		return err
	}
	if _, err = m.backup(timestampName("pre-restore"), true); err != nil {
		if plan.database == nil || !errors.Is(err, errIntegrity) {
			return fmt.Errorf("creating pre-restore backup: %w", err)
		}
		return m.restoreDamaged(plan, stage)
	}
	return plan.commit()
}

// Quarantine a confirmed corrupt main file only when the replacement is valid
// and there are no pending WAL or rollback journal bytes.
func (m *Manager) restoreDamaged(plan restorePlan, stage string) (err error) {
	db := plan.database
	if err = copyDatabase(db.source, filepath.Join(stage, "validated.db")); err != nil {
		return fmt.Errorf("validating replacement database: %w", err)
	}
	suffixes := []string{""}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		path := db.target + suffix
		info, e := os.Lstat(path)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return e
		}
		if !info.Mode().IsRegular() || suffix == "-journal" || suffix == "-wal" && info.Size() > 0 {
			return fmt.Errorf("cannot isolate damaged database while %s may be active", path)
		}
		suffixes = append(suffixes, suffix)
	}
	dir, err := os.MkdirTemp(m.dataDir, "corrupt-*")
	if err != nil {
		return err
	}
	saved := filepath.Join(dir, "sm.db")
	var moved []string
	defer func() {
		if err == nil {
			return
		}
		for i := len(moved) - 1; i >= 0; i-- {
			suffix := moved[i]
			target := db.target + suffix
			if _, e := os.Lstat(target); !os.IsNotExist(e) {
				err = fmt.Errorf("%w (original database files preserved in %s)", err, dir)
				return
			}
			if e := os.Rename(saved+suffix, target); e != nil {
				err = errors.Join(err, e)
				return
			}
		}
		_ = os.Remove(dir)
	}()
	for _, suffix := range suffixes {
		if err = os.Rename(db.target+suffix, saved+suffix); err != nil {
			return err
		}
		moved = append(moved, suffix)
	}
	if _, err = m.backup(timestampName("pre-restore"), true); err != nil {
		return fmt.Errorf("backing up configuration: %w", err)
	}
	return plan.commit()
}

func (m *Manager) stageRestore(path, dir string) (restorePlan, error) {
	var plan restorePlan
	f, err := os.Open(path)
	if err != nil {
		return plan, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(bufio.NewReaderSize(f, 256<<10))
	if err != nil {
		return plan, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	plan.buf = make([]byte, copyBufferSize)
	seen := map[string]bool{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return plan, err
		}
		target, ok, err := m.resolveTargetPath(h.Name)
		if err != nil {
			return plan, err
		}
		if !ok {
			continue
		}
		if h.Typeflag != tar.TypeReg || seen[target] {
			return plan, fmt.Errorf("invalid or duplicate entry %q", h.Name)
		}
		seen[target] = true
		name := strings.ReplaceAll(h.Name, `\`, "/")
		base := m.registryDir
		if strings.HasPrefix(name, "profiles/") {
			base = m.profilesDir
		} else if name == "data/sm.db" {
			base = m.dataDir
		}
		if err = checkTarget(base, target); err != nil {
			return plan, err
		}
		file, err := os.CreateTemp(dir, "file-*")
		if err != nil {
			return plan, err
		}
		_, err = io.CopyBuffer(file, tr, plan.buf)
		if err = errors.Join(err, file.Close()); err != nil {
			return plan, err
		}
		entry := restoreEntry{file.Name(), target, h.FileInfo().Mode().Perm()}
		if name == "data/sm.db" {
			if h.Size == 0 {
				return plan, errors.New("empty database in archive")
			}
			plan.database = &entry
		} else {
			plan.files = append(plan.files, entry)
		}
	}
	// The archive order cannot determine whether a path is a file or a directory.
	for target := range seen {
		for parent := filepath.Dir(target); parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
			if seen[parent] {
				return plan, fmt.Errorf("restore target %q is also a file", parent)
			}
		}
	}
	// tar EOF can precede the gzip CRC and size trailer.
	_, err = io.Copy(io.Discard, gz)
	return plan, err
}

func checkTarget(base, target string) error {
	for p := target; p != filepath.Clean(base); p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if (p == target && !info.Mode().IsRegular()) || (p != target && !info.IsDir()) {
			return fmt.Errorf("restore target conflict: %s", p)
		}
	}
	return nil
}

// Stage replacements beside each target, even when roots span filesystems.
// Retain originals until the final SQLite transaction succeeds.
func (p restorePlan) commit() (err error) {
	var undo []func() error
	var dirs []string
	defer func() {
		if err != nil {
			for i := len(undo) - 1; i >= 0; i-- {
				err = errors.Join(err, undo[i]())
			}
			// Never delete an original if rollback itself failed.
			return
		}
		for i := len(dirs) - 1; i >= 0; i-- {
			_ = os.RemoveAll(dirs[i])
		}
	}()
	for _, entry := range p.files {
		parent := filepath.Dir(entry.target)
		var missing []string
		for d := parent; d != filepath.Dir(d); d = filepath.Dir(d) {
			if _, e := os.Stat(d); !os.IsNotExist(e) {
				break
			}
			missing = append(missing, d)
		}
		for i := len(missing) - 1; i >= 0; i-- {
			d := missing[i]
			if err = os.Mkdir(d, 0755); err != nil {
				return err
			}
			undo = append(undo, func() error { return os.Remove(d) })
		}
		dir, e := os.MkdirTemp(parent, ".sm-restore-*")
		if e != nil {
			return e
		}
		dirs = append(dirs, dir)
		undo = append(undo, func() error { return os.Remove(dir) })
		next := filepath.Join(dir, "next")
		old := filepath.Join(dir, "old")
		if err = entry.write(next, p.buf); err != nil {
			_ = os.Remove(next)
			return err
		}
		if info, statErr := os.Lstat(entry.target); statErr == nil {
			if !info.Mode().IsRegular() {
				_ = os.Remove(next)
				return fmt.Errorf("restore target changed: %s", entry.target)
			}
			if err = os.Rename(entry.target, old); err != nil {
				_ = os.Remove(next)
				return err
			}
			undo = append(undo, func() error { return os.Rename(old, entry.target) })
		} else if os.IsNotExist(statErr) {
			undo = append(undo, func() error {
				if e := os.Remove(entry.target); !os.IsNotExist(e) {
					return e
				}
				return nil
			})
		} else {
			_ = os.Remove(next)
			return statErr
		}
		if err = os.Rename(next, entry.target); err != nil {
			_ = os.Remove(next)
			return err
		}
	}
	if db := p.database; db != nil {
		return copyDatabase(db.source, db.target)
	}
	return nil
}

func (e restoreEntry) write(path string, buf []byte) error {
	in, err := os.Open(e.source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, e.mode)
	if err != nil {
		return err
	}
	if len(buf) == 0 {
		buf = make([]byte, copyBufferSize)
	}
	_, err = io.CopyBuffer(out, in, buf)
	return errors.Join(err, out.Sync(), out.Close())
}
