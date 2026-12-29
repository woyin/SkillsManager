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

// hashResult holds the memoized outcome of one directory hash computation.
type hashResult struct {
	fullHash   string
	sourceHash string
	err        error
}

// hashCall is an in-flight or completed cache entry; done is closed once
// result is populated so concurrent aliases wait instead of re-hashing.
type hashCall struct {
	done   chan struct{}
	result hashResult
}

// hashCache memoizes directory hashes by canonical (symlink-resolved) path so
// that multiple agent destinations pointing at the same registry original are
// walked and hashed only once per Inspect call. Callers may share a cache for
// both expected (registry) and actual (installed) hashes.
type hashCache struct {
	mu      sync.Mutex
	entries map[string]*hashCall
	// compute defaults to hashDirectoryDual; tests may substitute a counter.
	compute func(dir string) (fullHash, sourceHash string, err error)
}

func newHashCache() *hashCache {
	return &hashCache{
		entries: make(map[string]*hashCall),
		compute: hashDirectoryDual,
	}
}

// canonicalHashKey resolves symlinks and makes the path absolute so distinct
// agent symlinks to the same real directory collapse onto one cache entry.
// Paths that cannot be resolved (e.g. missing) fall back to their cleaned form.
func canonicalHashKey(dir string) string {
	resolved := dir
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		resolved = r
	}
	if abs, err := filepath.Abs(resolved); err == nil {
		return abs
	}
	return filepath.Clean(resolved)
}

// hashDual returns the full and source hashes for dir, computing them at most
// once per canonical path. Concurrent callers for the same path wait for the
// single in-flight computation and observe its result (including errors).
func (c *hashCache) hashDual(dir string) (string, string, error) {
	key := canonicalHashKey(dir)
	c.mu.Lock()
	if call, ok := c.entries[key]; ok {
		c.mu.Unlock()
		<-call.done
		return call.result.fullHash, call.result.sourceHash, call.result.err
	}
	call := &hashCall{done: make(chan struct{})}
	c.entries[key] = call
	c.mu.Unlock()

	call.result.fullHash, call.result.sourceHash, call.result.err = c.compute(key)
	close(call.done)
	return call.result.fullHash, call.result.sourceHash, call.result.err
}

func (c *hashCache) hash(dir string) (string, error) {
	full, _, err := c.hashDual(dir)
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
