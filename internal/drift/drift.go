// Package drift inspects project skill installations without modifying them.
package drift

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/woyin/skills-manager/internal/installer"
	"github.com/woyin/skills-manager/internal/lifecycle"
	"github.com/woyin/skills-manager/internal/lockfile"
	"github.com/woyin/skills-manager/internal/project"
	"github.com/woyin/skills-manager/internal/registry"
	"github.com/woyin/skills-manager/internal/tool"
)

type Report struct {
	Project string  `json:"project"`
	Skills  []Skill `json:"skills"`
}

type Skill struct {
	Name         string `json:"name"`
	Path         string `json:"path"`
	Status       string `json:"status"`
	Baseline     string `json:"baseline"`
	Source       string `json:"source"`
	Version      string `json:"version"`
	Commit       string `json:"commit,omitempty"`
	ExpectedHash string `json:"expected_hash"`
	ActualHash   string `json:"actual_hash"`
	Detail       string `json:"detail,omitempty"`
}

func (r Report) HasIssues() bool {
	for _, skill := range r.Skills {
		if skill.Status != "clean" {
			return true
		}
	}
	return false
}

func Inspect(ctx context.Context, projectDir, projectArg, dbPath, registryDir string) (Report, error) {
	report := Report{Project: projectDir, Skills: []Skill{}}
	info, err := os.Stat(projectDir)
	if err != nil {
		return report, err
	}
	if !info.IsDir() {
		return report, fmt.Errorf("project path is not a directory: %s", projectDir)
	}
	lock, err := lockfile.NewManager(projectDir).Load()
	if err != nil {
		return report, err
	}
	paths, err := installationPaths(ctx, dbPath, projectDir, projectArg)
	if err != nil {
		return report, fmt.Errorf("reading installation history: %w", err)
	}

	targets := make(map[string]bool)
	for _, target := range installer.TargetDirectories(tool.AllTools(), projectDir, installer.ProjectScope) {
		targets[target.Directory] = true
	}
	tracked := make(map[string]map[string]bool)
	cfg, err := project.NewManager(projectDir).Load()
	if err != nil {
		return report, err
	}
	if cfg.Curation != nil {
		for agent, names := range cfg.Curation.Managed {
			t := tool.ToolByName(agent)
			if t == nil {
				return report, fmt.Errorf("unknown managed agent %q", agent)
			}
			dir := tool.GetProjectSkillDir(*t, projectDir)
			if dir == "" {
				return report, fmt.Errorf("no project skill directory for %q", agent)
			}
			for _, name := range names {
				if !singleComponent(name) {
					return report, fmt.Errorf("invalid managed skill name %q", name)
				}
				track(tracked, name, filepath.Join(dir, name))
			}
		}
	}
	for _, recorded := range paths {
		path, err := filepath.Abs(recorded)
		if err != nil {
			return report, err
		}
		if targets[filepath.Dir(path)] {
			track(tracked, filepath.Base(path), path)
		}
	}
	for _, name := range lock.SortedNames() {
		if !singleComponent(name) {
			return report, fmt.Errorf("invalid locked skill name %q", name)
		}
		if err := trackLocked(tracked, projectDir, targets, name, lock.Skills[name]); err != nil {
			return report, err
		}
	}

	reg := registry.New(registryDir)
	cache := newHashCache()
	type inspectTask struct{ name, path string }
	type baselineCache struct {
		once  sync.Once
		skill Skill
	}
	tasks := make([]inspectTask, 0, len(tracked))
	for name, paths := range tracked {
		for path := range paths {
			tasks = append(tasks, inspectTask{name: name, path: path})
		}
	}
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].name != tasks[j].name {
			return tasks[i].name < tasks[j].name
		}
		return tasks[i].path < tasks[j].path
	})
	baselines := make(map[string]*baselineCache, len(tracked))
	for name := range tracked {
		baselines[name] = &baselineCache{}
	}

	results := make([]Skill, len(tasks))
	workers := runtime.GOMAXPROCS(0)
	if workers > len(tasks) {
		workers = len(tasks)
	}
	var (
		next      atomic.Int64
		wg        sync.WaitGroup
		errMu     sync.Mutex
		cancelErr error
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		if cancelErr == nil {
			cancelErr = err
		}
		errMu.Unlock()
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				idx := int(next.Add(1) - 1)
				if idx >= len(tasks) {
					return
				}
				if err := ctx.Err(); err != nil {
					recordErr(err)
					return
				}
				task := tasks[idx]
				entry := baselines[task.name]
				entry.once.Do(func() {
					entry.skill = expectedSkill(reg, task.name, lock.Skills[task.name], cache)
				})
				skill := entry.skill
				skill.Path = task.path
				inspectSkill(&skill, reg, cache)
				results[idx] = skill
			}
		}()
	}
	wg.Wait()
	if cancelErr != nil {
		return report, cancelErr
	}
	report.Skills = append(report.Skills, results...)
	sort.Slice(report.Skills, func(i, j int) bool {
		a, b := report.Skills[i], report.Skills[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Path < b.Path
	})
	return report, nil
}

func singleComponent(name string) bool {
	return filepath.IsLocal(name) && name != "." && filepath.Base(name) == name
}

func track(tracked map[string]map[string]bool, name, path string) {
	if tracked[name] == nil {
		tracked[name] = make(map[string]bool)
	}
	tracked[name][path] = true
}

func trackLocked(tracked map[string]map[string]bool, projectDir string, targets map[string]bool, name string, entry *lockfile.SkillEntry) error {
	if entry == nil {
		return fmt.Errorf("null lock entry for %q", name)
	}
	// The lock records explicit Eve subagents. Other agent destinations are
	// inferred from existing project installations or the installation history.
	for _, sub := range entry.Subagents {
		if sub != "" && sub != "." && !singleComponent(sub) {
			return fmt.Errorf("invalid locked Eve subagent %q for %q", sub, name)
		}
	}
	eve := tool.ToolByName("eve")
	if eve != nil && len(entry.Subagents) != 0 {
		jobs := lifecycle.BuildJobs([]tool.Tool{*eve}, []registry.DiscoveredSkill{{Name: name}}, lifecycle.BuildOptions{
			Project: true, ProjectDir: projectDir, Subagents: entry.Subagents,
		})
		for _, job := range jobs {
			track(tracked, name, job.Dest)
		}
	}
	for root := range targets {
		path := filepath.Join(root, name)
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			track(tracked, name, path)
		}
	}
	if len(tracked[name]) == 0 {
		track(tracked, name, "")
	}
	return nil
}

func expectedSkill(reg *registry.Registry, name string, entry *lockfile.SkillEntry, cache *hashCache) Skill {
	skill := Skill{Name: name}
	if entry != nil {
		skill.Baseline = "lock"
		skill.Source = entry.Source
		if skill.Source == "" {
			skill.Source = entry.SourceURL
		}
		skill.Version = entry.Ref
		skill.ExpectedHash = entry.ComputedHash
		if skill.ExpectedHash == "" {
			skill.Detail = "lock entry has no expected hash"
		}
		return skill
	}

	skill.Baseline = "registry"
	match, err := reg.ResolveUniqueSkill(name)
	if err != nil {
		skill.Detail = err.Error()
		return skill
	}
	skill.Source = match.Path
	skill.ExpectedHash, err = cache.hash(match.Path)
	if err != nil {
		skill.Detail = "hashing Registry original: " + err.Error()
		return skill
	}
	if origin := reg.ReadOrigin(match.Path); origin.Valid {
		skill.Source = origin.Origin.Source
		skill.Version = origin.Origin.Ref
		skill.Commit = origin.Origin.Commit
	}
	return skill
}

func inspectSkill(skill *Skill, reg *registry.Registry, cache *hashCache) {
	if skill.Path == "" {
		skill.Status, skill.Detail = "missing", "no installation found in project agent directories"
		return
	}
	info, err := os.Lstat(skill.Path)
	if errors.Is(err, os.ErrNotExist) {
		skill.Status, skill.Detail = "missing", "installation path does not exist"
		return
	}
	if err != nil {
		skill.Status, skill.Detail = "unverifiable", err.Error()
		return
	}
	dir := skill.Path
	if info.Mode()&os.ModeSymlink != 0 {
		// Stat exposes ELOOP consistently, whereas EvalSymlinks may return a plain error.
		if _, err = os.Stat(dir); err != nil {
			skill.Status, skill.Detail = linkErrorStatus(err), err.Error()
			return
		}
		dir, err = filepath.EvalSymlinks(dir)
		if err != nil {
			skill.Status, skill.Detail = linkErrorStatus(err), err.Error()
			return
		}
	}

	fullHash, sourceHash, err := cache.hashDual(dir)
	skill.ActualHash = fullHash
	if err != nil {
		var linkErr *brokenLinkError
		skill.Status = "unverifiable"
		if errors.As(err, &linkErr) {
			skill.Status = "broken_link"
		}
		skill.Detail = err.Error()
		return
	}
	origin := reg.ReadOrigin(dir)
	if origin.Valid {
		if skill.Source == "" {
			skill.Source = origin.Origin.Source
		}
		if skill.Version == "" {
			skill.Version = origin.Origin.Ref
		}
		if skill.Commit == "" {
			skill.Commit = origin.Origin.Commit
		}
	}
	manifest, err := os.Stat(filepath.Join(dir, "SKILL.md"))
	switch {
	case errors.Is(err, os.ErrNotExist), err == nil && !manifest.Mode().IsRegular():
		skill.Status, skill.Detail = "missing", "missing regular SKILL.md"
	case err != nil:
		skill.Status, skill.Detail = "unverifiable", err.Error()
	case skill.ExpectedHash == "":
		skill.Status = "unverifiable"
	case skill.ExpectedHash == skill.ActualHash:
		skill.Status = "clean"
	default:
		skill.Status = "modified"
		if skill.Baseline == "lock" && origin.Valid {
			compareWithoutOrigin(skill, sourceHash)
		}
	}
}

func linkErrorStatus(err error) string {
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ELOOP) {
		return "broken_link"
	}
	return "unverifiable"
}
