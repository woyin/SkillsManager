package drift

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

type brokenLinkError struct{ err error }

func (e *brokenLinkError) Error() string { return e.err.Error() }

const hashBufferSize = 32 * 1024

var (
	hashBufferPool = sync.Pool{
		New: func() any {
			buf := make([]byte, hashBufferSize)
			return &buf
		},
	}
	hashSeparator = []byte{0}
)

// hashDirectoryDual computes the full and source (excluding the root
// .sm-origin.json provenance file) SHA-256 hashes with one directory walk and
// one read of each file. Its byte format matches lockfile.ComputeHash and
// lockfile.ComputeSourceHash.
func hashDirectoryDual(dir string) (fullHash, sourceHash string, err error) {
	info, err := os.Stat(dir)
	if err != nil {
		return "", "", err
	}
	if !info.IsDir() {
		return "", "", fmt.Errorf("skill path is not a directory: %s", dir)
	}

	var paths []string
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
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		paths = append(paths, rel)
		return nil
	})
	if err != nil {
		return "", "", err
	}

	sort.Strings(paths)

	full := sha256.New()
	source := sha256.New()
	bufPtr := hashBufferPool.Get().(*[]byte)
	buf := *bufPtr
	defer hashBufferPool.Put(bufPtr)

	for _, rel := range paths {
		relNorm := filepath.ToSlash(rel)
		excluded := rel == ".sm-origin.json"
		f, err := os.Open(filepath.Join(dir, rel))
		if err != nil {
			return "", "", fmt.Errorf("reading %s: %w", rel, err)
		}
		full.Write([]byte(relNorm))
		full.Write(hashSeparator)
		if !excluded {
			source.Write([]byte(relNorm))
			source.Write(hashSeparator)
		}
		for {
			n, readErr := f.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				full.Write(chunk)
				if !excluded {
					source.Write(chunk)
				}
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				f.Close()
				return "", "", fmt.Errorf("hashing %s: %w", rel, readErr)
			}
		}
		f.Close()
		full.Write(hashSeparator)
		if !excluded {
			source.Write(hashSeparator)
		}
	}

	return hex.EncodeToString(full.Sum(nil)), hex.EncodeToString(source.Sum(nil)), nil
}

func hashDirectory(dir string) (string, error) {
	full, _, err := hashDirectoryDual(dir)
	return full, err
}

// Direct installs hash their source before adding the root origin sidecar.
// Updates can hash the complete installed tree, so try the existing lock
// hash first, then its exact byte format with only that sidecar excluded.
func compareWithoutOrigin(skill *Skill, sourceHash string) {
	if sourceHash == skill.ExpectedHash {
		skill.ActualHash = sourceHash
		skill.Status = "clean"
	}
}
