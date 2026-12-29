// origin.go 承接 Registry Origin 的分组、source cache 刷新与原件回写。
// 一条内聚业务路径：同一 Source+Ref 的技能作为一组，先刷新/对齐 cache，
// 再用 updater.Apply 原子替换 Registry 原件并写入 registry schema 的 origin。
// 输出与范围选择留给 cmd。
//
// Input: fmt, os, os/exec, path/filepath, strings, github.com/woyin/skills-manager/internal/registry, github.com/woyin/skills-manager/internal/sourcecache
// Output: type OriginTarget, type OriginGroup, func (OriginGroup) IsPinned, func GroupOriginTargets, type TargetFailure, type GroupResult, type Options, func RefreshOriginGroup, func RewriteOriginTargets
// Pos: 业务层-Registry 来源刷新（分组/缓存/回写）
package updater

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/woyin/skills-manager/internal/history"
	"github.com/woyin/skills-manager/internal/registry"
	"github.com/woyin/skills-manager/internal/sourcecache"
)

// OriginTarget 是一个待刷新的 Registry 原件及其 provenance。
type OriginTarget struct {
	Name     string
	SkillDir string
	Origin   registry.SkillOrigin
}

// OriginGroup 是同 Source+Ref 的一组技能；RefKind 决定是否 pinned。
type OriginGroup struct {
	Source  string
	Ref     string
	RefKind registry.RefKind
	Targets []OriginTarget
}

// IsPinned 报告该组是否 pinned（不自动前进）。
// tag/commit → pinned；default-branch/branch → tracking；
// 旧 metadata（refKind 未知）→ 非空 ref 保守视为 pinned（保留旧行为）。
func (g OriginGroup) IsPinned() bool {
	switch g.RefKind {
	case registry.RefTag, registry.RefCommit:
		return true
	case registry.RefBranch, registry.RefDefaultBranch:
		return false
	default:
		return g.Ref != ""
	}
}

// GroupOriginTargets 按 Source+Ref 分组，保持首次出现顺序。
func GroupOriginTargets(targets []OriginTarget) []OriginGroup {
	index := make(map[string]int, len(targets))
	var groups []OriginGroup
	for _, t := range targets {
		key := t.Origin.Source + "\x00" + t.Origin.Ref
		if i, ok := index[key]; ok {
			groups[i].Targets = append(groups[i].Targets, t)
			continue
		}
		index[key] = len(groups)
		groups = append(groups, OriginGroup{
			Source:  t.Origin.Source,
			Ref:     t.Origin.Ref,
			RefKind: t.Origin.RefKind,
			Targets: []OriginTarget{t},
		})
	}
	return groups
}

// TargetFailure 记录一个技能级失败。
type TargetFailure struct {
	Name     string
	SkillDir string
	Err      error
}

// GroupResult 汇总一组刷新的结果。
type GroupResult struct {
	Source       string
	Ref          string
	Pinned       bool
	CommitBefore string
	CommitAfter  string
	Written      int
	Failures     []TargetFailure
}

// Options 是模块的显式输入；调用方（cmd）提供 Registry 与数据目录。
type Options struct {
	RegistryDir string
	DataDir     string
}

// RefreshOriginGroup 刷新一组同 Source+Ref 的技能：
//   - pinned：不前进 cache，只确保 cache 存在并回写当前 pin 内容；
//   - tracking：拉取 cache（detached 视为 pinned，dirty/拉取失败为组级错误），
//     回写新内容。
//
// 返回的 error 只表示组级失败（cache 获取、pull、状态检查）；技能级失败进
// GroupResult.Failures，调用方据此保持 Source 隔离与计数。
func RefreshOriginGroup(g OriginGroup, opts Options) (GroupResult, error) {
	res := GroupResult{Source: g.Source, Ref: g.Ref}
	store := sourcecache.New(opts.DataDir)

	if g.IsPinned() {
		cache, err := store.Acquire(g.Source, g.Ref, false)
		if err != nil {
			return res, err
		}
		res.Pinned = true
		res.CommitBefore = HeadHash(cache.Path)
		res.CommitAfter = res.CommitBefore
		res.Written, res.Failures = rewriteOriginTargets(cache.Path, g.Targets, opts, res.CommitBefore, false)
		return res, nil
	}

	cacheRef := ""
	if g.RefKind == registry.RefBranch {
		cacheRef = g.Ref
	}
	cache, err := store.Acquire(g.Source, cacheRef, false)
	if err != nil {
		return res, err
	}
	res.CommitBefore = HeadHash(cache.Path)

	if detached, err := IsDetached(cache.Path); err != nil {
		return res, err
	} else if detached {
		res.Pinned = true
		res.CommitAfter = res.CommitBefore
		res.Written, res.Failures = rewriteOriginTargets(cache.Path, g.Targets, opts, res.CommitBefore, false)
		return res, nil
	}

	if dirty, err := IsDirty(cache.Path); err != nil {
		return res, err
	} else if dirty {
		return res, fmt.Errorf("local changes present in source cache")
	}
	if out, pullErr := exec.Command("git", "-C", cache.Path, "pull", "--ff-only").CombinedOutput(); pullErr != nil {
		return res, fmt.Errorf("%v\n%s", pullErr, out)
	}
	res.CommitAfter = HeadHash(cache.Path)

	// metadata 回写失败不影响内容刷新（保留既有行为）。
	_, metaPath := sourcecache.Paths(opts.DataDir, g.Source, "")
	meta, _ := sourcecache.ReadMetadata(metaPath)
	meta.Source = g.Source
	meta.Commit = res.CommitAfter
	_ = sourcecache.WriteMetadata(metaPath, meta)

	// 同一 cacheDir 的 HEAD 已知：复用 CommitAfter，避免回写阶段再调用 HeadHash。
	// 仅当本次 pull 前后 commit 相同且所有目标已记录同一 commit 时才跳过重写；
	// 任何目标需要更新时保持整组原子回写语义。
	unchanged := res.CommitBefore != "" && res.CommitBefore == res.CommitAfter
	res.Written, res.Failures = rewriteOriginTargets(cache.Path, g.Targets, opts, res.CommitAfter, unchanged)
	return res, nil
}

// rewriteInfo 记录单个目标回写所需的 preflight 上下文。
type rewriteInfo struct {
	name         string
	origin       registry.SkillOrigin
	beforeHadErr bool
}

// RewriteOriginTargets 从 cacheDir 按 origin 子路径覆盖 Registry 原件。
// 同一 Source 的所有技能先统一 stage + lint，再一次性提交；任一技能失败
// （含 cache 内源路径缺失）时整组保持旧内容。返回成功写入数与该组失败项。
func RewriteOriginTargets(cacheDir string, targets []OriginTarget, opts Options) (int, []TargetFailure) {
	return rewriteOriginTargets(cacheDir, targets, opts, "", false)
}

// rewriteOriginTargets 是 RewriteOriginTargets 的内部实现：
//   - commit 非空时直接复用调用方已知的 HEAD（避免对同一 cacheDir 重复 HeadHash）；
//   - skipUnchanged 为 true 时，若所有目标的 origin.Commit 已等于 commit 且
//     SkillDir 均存在，则整组跳过无意义的拷贝/重写（返回 0, nil）。
func rewriteOriginTargets(cacheDir string, targets []OriginTarget, opts Options, commit string, skipUnchanged bool) (int, []TargetFailure) {
	if len(targets) == 0 {
		return 0, nil
	}
	if commit == "" {
		commit = HeadHash(cacheDir)
	}
	if skipUnchanged && commit != "" {
		allUnchanged := true
		for _, t := range targets {
			if t.Origin.Commit != commit {
				allUnchanged = false
				break
			}
			// 仅当 Registry 原件内容确实与 cache 一致时才跳过：直接编辑过
			// 原件的场景仍需回写（并留下 history 快照）。
			src := cacheDir
			if rel := originSubPath(t.Origin); rel != "" && rel != "." {
				src = filepath.Join(cacheDir, rel)
			}
			if !dirContentEqual(src, t.SkillDir) {
				allUnchanged = false
				break
			}
		}
		if allUnchanged {
			return 0, nil
		}
	}
	reg := registry.New(opts.RegistryDir)

	plan := make([]Target, 0, len(targets))
	infos := make(map[string]rewriteInfo, len(targets))
	failures := make([]TargetFailure, 0)

	for _, t := range targets {
		src := cacheDir
		if rel := originSubPath(t.Origin); rel != "" && rel != "." {
			src = filepath.Join(cacheDir, rel)
		}
		if _, err := os.Stat(src); err != nil {
			failures = append(failures, TargetFailure{
				Name: t.Name, SkillDir: t.SkillDir,
				Err: fmt.Errorf("%s: skill path %q missing in cache: %w", t.Name, originSubPath(t.Origin), err),
			})
			continue
		}
		beforeHadErr := false
		if rel := registrySkillRel(opts.RegistryDir, t.SkillDir); rel != "" {
			beforeHadErr = reg.LintSkill(rel).HasErrors()
		}
		plan = append(plan, Target{Name: t.Name, SourceDir: src, Destination: t.SkillDir})
		infos[t.SkillDir] = rewriteInfo{name: t.Name, origin: t.Origin, beforeHadErr: beforeHadErr}
	}

	// 任一源缺失：整组不写，返回全部目标的失败（保持旧的“整组中止”语义）。
	if len(failures) > 0 {
		for _, t := range targets {
			already := false
			for _, f := range failures {
				if f.SkillDir == t.SkillDir {
					already = true
					break
				}
			}
			if !already {
				failures = append(failures, TargetFailure{Name: t.Name, SkillDir: t.SkillDir, Err: fmt.Errorf("source update aborted: sibling source path missing")})
			}
		}
		return 0, failures
	}

	_, err := Apply(plan, Hooks{
		Prepare: func(target Target, staged string) error {
			info := infos[target.Destination]
			// Source cache 不携带 Registry provenance：先删掉带入的 origin，
			// 再按 registry schema 写回。
			_ = os.Remove(filepath.Join(staged, registry.OriginFile))
			origin := info.origin
			origin.Commit = commit
			if err := reg.WriteOrigin(staged, origin); err != nil {
				return fmt.Errorf("origin write %s: %w", info.name, err)
			}
			return nil
		},
		Validate: func(target Target, staged string) error {
			info := infos[target.Destination]
			rel := registrySkillRel(opts.RegistryDir, staged)
			if rel == "" {
				return fmt.Errorf("staging path %q is outside registry", staged)
			}
			if !info.beforeHadErr && reg.LintSkill(rel).HasErrors() {
				return fmt.Errorf("updated skill %s failed validation", info.name)
			}
			if opts.DataDir != "" {
				if _, err := os.Lstat(filepath.Join(target.Destination, "SKILL.md")); err == nil {
					if _, err = history.Save(opts.DataDir, info.name, target.Destination); err != nil {
						return fmt.Errorf("save history for %s: %w", info.name, err)
					}
				} else if !os.IsNotExist(err) {
					return err
				}
			}
			return nil
		},
	})
	if err != nil {
		out := make([]TargetFailure, 0, len(plan))
		for _, t := range plan {
			out = append(out, TargetFailure{Name: t.Name, SkillDir: t.Destination, Err: err})
		}
		return 0, out
	}
	return len(plan), nil
}

// dirContentEqual 报告 src 与 dst 目录内容是否一致，忽略 Registry 的
// origin 元数据文件与 .git 目录（cache 子路径不含这些）。
// 先比较相对路径集合与条目元数据（类型、大小、可执行位、符号链接目标），
// 任何差异立即返回 false；仅当元数据全部匹配时才读取文件内容比对 SHA-256，
// 避免“明显不同”的目录仍全量读文件做哈希。
func dirContentEqual(src, dst string) bool {
	srcEntries, err := dirEntries(src)
	if err != nil {
		return false
	}
	dstEntries, err := dirEntries(dst)
	if err != nil || len(srcEntries) != len(dstEntries) {
		return false
	}
	for rel, se := range srcEntries {
		de, ok := dstEntries[rel]
		if !ok || se != de {
			return false
		}
	}
	// 路径与大小/类型全部匹配：逐文件比对内容哈希。
	for rel, se := range srcEntries {
		if se.kind != entryKindFile {
			continue
		}
		if !fileHashEqual(filepath.Join(src, filepath.FromSlash(rel)), filepath.Join(dst, filepath.FromSlash(rel))) {
			return false
		}
	}
	return true
}

const (
	entryKindFile uint8 = 'f'
	entryKindDir  uint8 = 'd'
	entryKindLink uint8 = 'l'
)

// dirEntryMeta 是无内容读取的条目元数据；可比较（==）。
// hash 仅对文件在第二阶段的 fileHash 中填充，不参与元数据比较。
type dirEntryMeta struct {
	kind uint8
	mode os.FileMode // 文件可执行位；符号链接为 0；目录为 0
	size int64
	link string // 符号链接目标
}

// dirEntries 遍历目录，返回相对路径 → 元数据（不读文件内容）。
// 与旧实现一致：跳过 .git 子树与顶层 .sm-origin.json。
func dirEntries(dir string) (map[string]dirEntryMeta, error) {
	entries := make(map[string]dirEntryMeta)
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			entries[rel] = dirEntryMeta{kind: entryKindDir}
			return nil
		}
		if rel == registry.OriginFile {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			entries[rel] = dirEntryMeta{kind: entryKindLink, link: target}
			return nil
		}
		entries[rel] = dirEntryMeta{
			kind: entryKindFile,
			mode: info.Mode().Perm() & 0111,
			size: info.Size(),
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// fileHashEqual 流式计算两个文件内容的 SHA-256 并比较。
func fileHashEqual(a, b string) bool {
	ha, err := hashFile(a)
	if err != nil {
		return false
	}
	hb, err := hashFile(b)
	if err != nil {
		return false
	}
	return ha == hb
}

// hashFile 返回文件内容的 SHA-256 摘要。
func hashFile(path string) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	f, err := os.Open(path)
	if err != nil {
		return sum, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return sum, err
	}
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

// originSubPath 返回技能在 source cache 中的相对路径。
// 新 schema 用 SubPath；旧 schema 用 RelPath。
func originSubPath(o registry.SkillOrigin) string {
	if o.SubPath != "" {
		return o.SubPath
	}
	return o.RelPath
}

// registrySkillRel 返回 registry 技能绝对路径相对 <registryDir>/skills 的路径；
// 不在该子树内时返回空串。语义与 cmd 的 skillRelForLint 一致，但显式接收
// registryDir，避免模块依赖 cmd 全局变量。
func registrySkillRel(registryDir, skillAbs string) string {
	skillsRoot := filepath.Join(registryDir, "skills")
	try := func(skill, root string) string {
		rel, err := filepath.Rel(root, skill)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return ""
		}
		return rel
	}
	if rel := try(skillAbs, skillsRoot); rel != "" {
		return rel
	}
	absSkill, err1 := filepath.EvalSymlinks(skillAbs)
	absRoot, err2 := filepath.EvalSymlinks(skillsRoot)
	if err1 != nil || err2 != nil {
		return ""
	}
	return try(absSkill, absRoot)
}
