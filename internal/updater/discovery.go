// discovery.go 承接“已安装技能 → 可更新目标”的发现与分类。
// 一条内聚业务路径：扫描项目/全局 agent 技能目录，把每个已装条目归类为
// git 仓库、origin 承载的 registry 原件、Well-Known Source 技能或孤儿。
// 模块只接收显式目录与 scope 参数（不读 cmd 全局变量），也提供
// PathInside/NearestGitRepo 的单一实现；文案、退出码与交互留在 cmd。
//
// Input: os, path/filepath, strings, github.com/woyin/skills-manager/internal/lockfile, github.com/woyin/skills-manager/internal/registry, github.com/woyin/skills-manager/internal/symlink, github.com/woyin/skills-manager/internal/tool
// Output: type DiscoverOptions, type Diagnostic, type DiscoveredOrigin, type DiscoveredWellKnownSkill, type DiscoveredTargets, func (DiscoveredTargets) Empty, func DiscoverInstalledTargets, func PathInside, func NearestGitRepo
// Pos: 业务层-已安装技能更新目标发现
package updater

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/woyin/skills-manager/internal/lockfile"
	"github.com/woyin/skills-manager/internal/registry"
	"github.com/woyin/skills-manager/internal/symlink"
	"github.com/woyin/skills-manager/internal/tool"
)

// DiscoverOptions 是发现阶段的显式输入。
// Options 提供 RegistryDir/DataDir；scope 与按名过滤由调用方决定。
type DiscoverOptions struct {
	Options
	ProjectDir     string
	Names          []string
	IncludeProject bool
	IncludeGlobal  bool
}

// Diagnostic 记录发现阶段被跳过的路径与原因。
// 与既有行为一致：扫描失败的目录不阻断整体发现，诊断只供调用方决定是否输出。
type Diagnostic struct {
	Op   string
	Path string
	Err  error
}

// DiscoveredOrigin 是带 legacy .sm-origin.json 的 registry 技能。
// Metadata 保留 UpdatedAt；registry schema 的视图仍由调用方按需读取。
type DiscoveredOrigin struct {
	Name     string
	SkillDir string
	Metadata OriginMetadata
	Origin   registry.SkillOrigin
}

// DiscoveredWellKnownSkill 是锁文件指向 Well-Known Source 的已装技能。
type DiscoveredWellKnownSkill struct {
	Name   string
	Source string
}

// DiscoveredTargets 是发现结果的四类目标，顺序与去重规则由发现流程决定。
type DiscoveredTargets struct {
	ProjectLinks    map[string]bool // Resolved Registry targets of project links, excluding copies and global installs.
	Skipped         []SkippedTarget
	Failures        []error
	GitRepos        []string
	Origins         []DiscoveredOrigin
	WellKnownSkills []DiscoveredWellKnownSkill
	Orphans         []string
}

// Empty 报告是否没有任何已发现的目标（含孤儿）。
func (t DiscoveredTargets) Empty() bool {
	return len(t.GitRepos) == 0 && len(t.Origins) == 0 &&
		len(t.WellKnownSkills) == 0 && len(t.Orphans) == 0 && len(t.Skipped) == 0 && len(t.Failures) == 0
}

// discoverer 持有一次发现过程的累积状态。
type discoverer struct {
	opts        DiscoverOptions
	targets     DiscoveredTargets
	diagnostics []Diagnostic
	seenRepo    map[string]bool
	seenOrigin  map[string]bool // skillDir / orphan key
	matched     map[string]bool

	reg             *registry.Registry               // 共享实例，避免每个条目 registry.New
	skillIndex      map[string][]registry.SkillMatch // name -> 命中（nil 表示构建失败，回退原解析）
	skillIndexBuilt bool
	rootResolved    map[string]string // 根目录 → EvalSymlinks 结果缓存
}

// DiscoverInstalledTargets 扫描已安装技能，收集 git 仓库、origin-backed
// registry 技能、Well-Known Source 技能与孤儿。scope 由 IncludeProject/
// IncludeGlobal 决定；ProjectDir 为空时项目 scope 不生效（保留旧行为）。
func DiscoverInstalledTargets(opts DiscoverOptions) (DiscoveredTargets, []Diagnostic) {
	d := &discoverer{
		opts: opts, targets: DiscoveredTargets{ProjectLinks: map[string]bool{}},
		seenRepo:   map[string]bool{},
		seenOrigin: map[string]bool{},
		matched:    map[string]bool{},
	}
	// 索引与根目录解析只在发现入口做一次，后续每个已装条目 O(1) 查询。
	d.skillMatchesIndex()
	d.resolvedRoot(opts.RegistryDir)
	d.resolvedRoot(filepath.Join(opts.DataDir, "sources"))
	for _, t := range tool.AllTools() {
		if opts.IncludeProject && opts.ProjectDir != "" {
			if dir := tool.GetProjectSkillDir(t, opts.ProjectDir); dir != "" {
				d.collectDir(dir, true)
			}
		}
		if opts.IncludeGlobal {
			d.collectDir(tool.GetGlobalSkillDir(t), false)
		}
	}
	if opts.IncludeProject && opts.ProjectDir != "" {
		d.collectLockedTargets()
	}
	for _, name := range opts.Names {
		if key := strings.ToLower(name); !d.matched[key] {
			d.targets.Failures = append(d.targets.Failures, fmt.Errorf("skill %q not found in the selected install scope", name))
			d.matched[key] = true
		}
	}
	return d.targets, d.diagnostics
}

// diagnose 记录一次跳过；不改写目标集合。
func (d *discoverer) diagnose(op, path string, err error) {
	d.diagnostics = append(d.diagnostics, Diagnostic{Op: op, Path: path, Err: err})
}

// collectDir 扫描某个 agent 技能目录，把其中每个已装技能归类写回结果。
// names 非空时只收集指定技能名。目录不存在是常态（该工具未安装技能），
// 只有真正不可读的目录才记诊断；两种情形都不中断发现。
func (d *discoverer) collectDir(dir string, project bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			d.diagnose("read-dir", dir, err)
		}
		return
	}
	nameSet := map[string]bool{}
	for _, n := range d.opts.Names {
		nameSet[strings.ToLower(n)] = true
	}
	for _, e := range entries {
		if len(nameSet) > 0 && !nameSet[strings.ToLower(e.Name())] {
			continue
		}
		d.classifyDirEntry(e.Name(), filepath.Join(dir, e.Name()), project)
	}
}

// SkippedTarget identifies a healthy original that does not track updates.
type SkippedTarget struct {
	Name  string
	Class registry.UpdateClass
}

// DiscoverRegistryTargets selects all originals, or resolves each requested name
// independently so resolution failures do not prevent other skills from updating.
func DiscoverRegistryTargets(opts Options, names []string) (DiscoveredTargets, error) {
	d := &discoverer{opts: DiscoverOptions{Options: opts}, seenRepo: map[string]bool{}, seenOrigin: map[string]bool{}}
	reg := d.registry()
	if len(names) == 0 {
		originals, err := reg.ListAllOriginals()
		if err != nil {
			return d.targets, fmt.Errorf("listing registry originals: %w", err)
		}
		for _, original := range originals {
			d.classifyContent(original.Name, original.Path, reg, opts.RegistryDir)
		}
		return d.targets, nil
	}
	seenNames := map[string]bool{}
	for _, name := range names {
		if seenNames[strings.ToLower(name)] {
			continue
		}
		seenNames[strings.ToLower(name)] = true
		if !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." {
			d.targets.Failures = append(d.targets.Failures, fmt.Errorf("invalid skill name %q", name))
			continue
		}
		resolvedPath, err := d.resolveUniqueSkill(name)
		if err != nil {
			d.targets.Failures = append(d.targets.Failures, err)
			continue
		}
		d.classifyContent(name, resolvedPath, reg, opts.RegistryDir)
	}
	return d.targets, nil
}

// registry 返回本次发现共享的 Registry 实例。
func (d *discoverer) registry() *registry.Registry {
	if d.reg == nil {
		d.reg = registry.New(d.opts.RegistryDir)
	}
	return d.reg
}

// skillMatchesIndex 惰性构建一次 name -> []SkillMatch 索引。
// 返回 (索引, 是否可用)；ListSkills 失败时索引不可用，调用方回退原解析。
func (d *discoverer) skillMatchesIndex() (map[string][]registry.SkillMatch, bool) {
	if !d.skillIndexBuilt {
		d.skillIndexBuilt = true
		if byCat, err := d.registry().ListSkills(); err == nil {
			idx := make(map[string][]registry.SkillMatch)
			skillsDir := filepath.Join(d.opts.RegistryDir, "skills")
			for cat, names := range byCat {
				for _, n := range names {
					idx[n] = append(idx[n], registry.SkillMatch{
						Path:     filepath.Join(skillsDir, cat, n),
						Category: cat,
					})
				}
			}
			d.skillIndex = idx
		}
	}
	return d.skillIndex, d.skillIndex != nil
}

// resolveUniqueSkill 用内存索引复刻 registry.ResolveUniqueSkill：
// 唯一命中返回原件路径；未命中返回 *registry.NameNotFoundError；
// 冲突罕见，直接委托 registry 构造与旧行为一致的 *NameConflictError。
func (d *discoverer) resolveUniqueSkill(name string) (string, error) {
	idx, ok := d.skillMatchesIndex()
	if !ok {
		res, err := d.registry().ResolveUniqueSkill(name)
		if err != nil {
			return "", err
		}
		return res.Path, nil
	}
	switch matches := idx[name]; len(matches) {
	case 0:
		return "", &registry.NameNotFoundError{Name: name}
	case 1:
		return matches[0].Path, nil
	default:
		_, err := d.registry().ResolveUniqueSkill(name)
		return "", err
	}
}

func (d *discoverer) classifyDirEntry(name, link string, project bool) {
	reg := d.registry()
	cacheRoot := filepath.Join(d.opts.DataDir, "sources")
	if symlink.IsSymlink(link) {
		if !symlink.PointInside(link, d.opts.RegistryDir) && !symlink.PointInside(link, cacheRoot) {
			return
		}
		d.matched[strings.ToLower(name)] = true
		target, err := filepath.EvalSymlinks(link)
		if err != nil {
			d.diagnose("eval-symlink", link, err)
			d.addOrphan(name, name)
			return
		}
		if project {
			d.targets.ProjectLinks[target] = true
		}
		d.classifyContent(name, target, reg, d.opts.RegistryDir, cacheRoot)
		return
	}
	if info, err := os.Stat(link); err != nil || !info.IsDir() {
		return
	}
	resolvedPath, err := d.resolveUniqueSkill(name)
	if err != nil {
		var conflict *registry.NameConflictError
		if errors.As(err, &conflict) {
			d.matched[strings.ToLower(name)] = true
			d.targets.Failures = append(d.targets.Failures, err)
			return
		}
		// An unmanaged directory is outside scope. A copy with provenance
		// identifies a managed install even when its original is missing.
		if _, err := os.Lstat(filepath.Join(link, registry.OriginFile)); err == nil {
			d.matched[strings.ToLower(name)] = true
			d.addOrphan(name, name)
		}
		return
	}
	d.matched[strings.ToLower(name)] = true
	d.classifyContent(name, resolvedPath, reg, d.opts.RegistryDir)
}

// classifyContent uses explicit provenance first and supports older originals
// and cache links backed directly by a Git checkout.
func (d *discoverer) classifyContent(name, path string, reg *registry.Registry, roots ...string) {
	if d.seenOrigin[path] {
		return
	}
	d.seenOrigin[path] = true
	if d.pathInside(path, d.opts.RegistryDir) {
		read := reg.ReadOrigin(path)
		if read.Valid {
			switch read.Class {
			case registry.ClassPinned, registry.ClassSnapshot:
				d.targets.Skipped = append(d.targets.Skipped, SkippedTarget{Name: name, Class: read.Class})
				return
			case registry.ClassTracking:
				if read.Origin.SourceKind == registry.SourceGit {
					meta, _ := ReadOriginMetadata(path)
					d.targets.Origins = append(d.targets.Origins, DiscoveredOrigin{Name: name, SkillDir: path, Metadata: meta, Origin: read.Origin})
					return
				}
			}
		}
		if read.HasFile {
			d.targets.Orphans = append(d.targets.Orphans, name)
			return
		}
	}
	if repo := d.nearestGitRepo(path, roots...); repo != "" {
		if !d.seenRepo[repo] {
			d.seenRepo[repo] = true
			d.targets.GitRepos = append(d.targets.GitRepos, repo)
		}
		return
	}
	d.targets.Orphans = append(d.targets.Orphans, name)
}

func (d *discoverer) addOrphan(name, key string) {
	if !d.seenOrigin[key] {
		d.seenOrigin[key] = true
		d.targets.Orphans = append(d.targets.Orphans, name)
	}
}

// collectLockedTargets includes explicit Eve subagents and Well-Known endpoints.
func (d *discoverer) collectLockedTargets() {
	lock, err := lockfile.NewManager(d.opts.ProjectDir).Load()
	if err != nil {
		d.diagnose("read-lockfile", d.opts.ProjectDir, err)
		return
	}
	selected := make(map[string]bool)
	for _, name := range d.opts.Names {
		selected[strings.ToLower(name)] = true
	}
	wellKnownNames := make(map[string]bool)
	for name, entry := range lock.Skills {
		if len(selected) > 0 && !selected[strings.ToLower(name)] {
			continue
		}
		if entry == nil || !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." {
			d.targets.Failures = append(d.targets.Failures, fmt.Errorf("invalid lock entry %q", name))
			continue
		}
		for _, sub := range entry.Subagents {
			if sub == "" || sub == "root" || sub == "." {
				continue
			}
			if !filepath.IsLocal(sub) || filepath.Base(sub) != sub {
				d.targets.Failures = append(d.targets.Failures, fmt.Errorf("invalid subagent %q", sub))
				continue
			}
			p := filepath.Join(d.opts.ProjectDir, "agent", "subagents", sub, "skills", name)
			d.classifyDirEntry(name, p, true)
		}
		if entry.SourceType != "well-known" || entry.SourceURL == "" {
			continue
		}
		d.targets.WellKnownSkills = append(d.targets.WellKnownSkills, DiscoveredWellKnownSkill{Name: name, Source: entry.SourceURL})
		wellKnownNames[strings.ToLower(name)] = true
		d.matched[strings.ToLower(name)] = true
	}
	if len(wellKnownNames) == 0 {
		return
	}
	filtered := d.targets.Orphans[:0]
	for _, name := range d.targets.Orphans {
		if !wellKnownNames[strings.ToLower(name)] {
			filtered = append(filtered, name)
		}
	}
	d.targets.Orphans = filtered
}

// PathInside 判断 path（解析符号链接后）是否位于 root 目录之内。
// 用 Rel 结果是否以 ".." 开头来判定，避免简单的 HasPrefix 误判
// （如 /a/b 与 /a/bbb）。供 update/cache/status 判断“安装是否指向 registry 或缓存”。
func PathInside(path, root string) bool {
	return pathInsideResolved(path, resolveRootPath(root))
}

// resolveRootPath 返回 root 经 Abs 与 EvalSymlinks 后的路径；
// Abs 失败返回 ""，EvalSymlinks 失败时回落 Abs 路径（保留旧行为）。
func resolveRootPath(root string) string {
	abs, err := filepath.Abs(root)
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

// pathInsideResolved 判断 path（解析符号链接后）是否位于已解析的 root 内。
func pathInsideResolved(path, resolvedRoot string) bool {
	if resolvedRoot == "" {
		return false
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(absPath); err == nil {
		absPath = resolved
	}
	rel, err := filepath.Rel(resolvedRoot, absPath)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolvedRoot 缓存根目录的 EvalSymlinks 结果，避免对相同根目录重复解析。
func (d *discoverer) resolvedRoot(root string) string {
	if r, ok := d.rootResolved[root]; ok {
		return r
	}
	r := resolveRootPath(root)
	if d.rootResolved == nil {
		d.rootResolved = map[string]string{}
	}
	d.rootResolved[root] = r
	return r
}

// pathInside 是 PathInside 的缓存版（根目录解析结果复用 discovered 缓存）。
func (d *discoverer) pathInside(path, root string) bool {
	return pathInsideResolved(path, d.resolvedRoot(root))
}

// nearestGitRepo 是 NearestGitRepo 的缓存版。
func (d *discoverer) nearestGitRepo(path string, roots ...string) string {
	resolved := make([]string, 0, len(roots))
	for _, root := range roots {
		if r := d.resolvedRoot(root); r != "" {
			resolved = append(resolved, r)
		}
	}
	return nearestGitRepoResolved(path, resolved)
}

// NearestGitRepo 从 path（解析符号链接后）逐级向上查找最近的含 .git 目录，
// 但不得越过任一 root（roots 经符号链接规范化后作为上界）。命中返回该仓库
// 路径，否则返回 ""。用于判定内容根是否落在可 git pull 的仓库里。
func NearestGitRepo(path string, roots ...string) string {
	n := make([]string, len(roots))
	for i, root := range roots {
		n[i] = resolveRootPath(root)
	}
	return nearestGitRepoResolved(path, n)
}

// nearestGitRepoResolved 是 roots 已解析后的向上查找实现。
func nearestGitRepoResolved(path string, roots []string) string {
	for p := path; p != "" && p != filepath.Dir(p); p = filepath.Dir(p) {
		inside := false
		for _, root := range roots {
			rel, err := filepath.Rel(root, p)
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				inside = true
				break
			}
		}
		if !inside {
			return ""
		}
		if _, err := os.Stat(filepath.Join(p, ".git")); err == nil {
			return p
		}
	}
	return ""
}
