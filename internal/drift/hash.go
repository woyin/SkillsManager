package drift

import (
	"fmt"

	"os"
	"path/filepath"

	"github.com/woyin/skills-manager/internal/lockfile"
)

type brokenLinkError struct{ err error }

func (e *brokenLinkError) Error() string { return e.err.Error() }

// Validate entries before invoking the lock hash, which opens every file.
// In particular, a special file such as a FIFO must not block this command.
func hashDirectory(dir string) (string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("skill path is not a directory: %s", dir)
	}
	err = filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := os.Stat(path)
		if err != nil {
			if entry.Type()&os.ModeSymlink != 0 && linkErrorStatus(err) == "broken_link" {
				return &brokenLinkError{err}
			}
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("cannot hash non-regular skill entry: %s", path)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return lockfile.ComputeHash(dir)
}

// Direct installs hash their source before adding the root origin sidecar.
// Updates can hash the complete installed tree, so try the existing lock
// hash first, then its exact byte format with only that sidecar excluded.
func compareWithoutOrigin(skill *Skill, dir string) {
	hash, err := lockfile.ComputeSourceHash(dir)
	if err != nil {
		skill.Status, skill.Detail = "unverifiable", err.Error()
		return
	}
	if hash == skill.ExpectedHash {
		skill.ActualHash = hash
		skill.Status = "clean"
	}
}
