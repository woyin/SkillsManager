// cmd/update.go 实现 `sm update`：默认刷新整个个人 Registry 中所有可更新原件
// （ADR 0008/0013/0014）；支持按技能名、--project/--global 安装范围过滤，以及
// --in-place 就地刷新 Copy Install。按 Source 隔离，任一失败退出码非零。

package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/spf13/cobra"
	"github.com/woyin/skills-manager/internal/concurrency"
	"github.com/woyin/skills-manager/internal/history"
	"github.com/woyin/skills-manager/internal/registry"
	"github.com/woyin/skills-manager/internal/symlink"
	"github.com/woyin/skills-manager/internal/tool"
	"github.com/woyin/skills-manager/internal/updater"
)

var (
	updateJSON, updatePreview bool
	updateGlobal              bool
	updateProject             bool
	updateYes                 bool
	updateDir                 string // --dir: 项目根（默认 cwd）；扫已安装

	updateInPlace bool // --in-place: 就地刷新项目内 Copy Install 实体，不动 registry
)

func updateLog() *os.File {
	if updateJSON {
		return os.Stderr
	}
	return os.Stdout
}
func finishCopyUpdate(updated, failed, missing, links, withoutOrigin int) error {
	if updateJSON {
		if err := json.NewEncoder(os.Stdout).Encode(updateSummary{Updated: updated, Skipped: links + withoutOrigin, Errors: failed + missing}); err != nil {
			return err
		}
	}
	if failed+missing > 0 {
		return fmt.Errorf("copy refresh: %d failed, %d missing cache", failed, missing)
	}
	return nil
}

var updateCmd = &cobra.Command{
	Use:     "update [skills...]",
	Aliases: []string{"up", "upgrade"},
	Short:   "Update Registry originals (default) or installed-scope skills",
	Long: `Refresh every updatable original in the personal Registry by default, so all
Link Installs across projects observe the refreshed content without visiting each
project (ADR 0008).

Scope:
  sm update                         entire Registry (default)
  sm update foo bar                 named Registry Skills only
  sm update --project [--dir PATH]  Registry Skills referenced by that project
  sm update --global                Registry Skills referenced by global Agent installs
  sm update --project --global      the union of both scopes

Tracking Git Skills (default branch or named branch) are updated; pinned tag/commit
Skills and local Snapshot Skills are healthy skips; Orphan Skills (damaged provenance)
are errors. Sources update independently — a failed source keeps its prior valid
originals while other sources continue, and any failure makes the exit nonzero.

  sm update --in-place              refresh project Copy Install entities from their
                                   own origin in place (no Registry change; Link
                                   Installs are no-ops; missing cache → run sm update)

Omit the former boolean --registry alias. --registry now requires a directory.
Non-interactive: sm update -y
`,
	RunE: func(cmd *cobra.Command, args []string) error {
		// --in-place：就地刷新项目内 Copy Install 实体（独立路径，不走 registry 刷新）。
		if updateInPlace {
			if len(args) > 0 || updateGlobal {
				return fmt.Errorf("--in-place refreshes all project copies and cannot be combined with names or --global")
			}
			dir := updateDir
			if dir == "" {
				wd, err := os.Getwd()
				if err != nil {
					return fmt.Errorf("getting working directory: %w", err)
				}
				dir = wd
			}
			return updateInPlaceInstalls(dir)
		}
		// 无范围参数时刷新整个 Registry。
		// named skills：按名过滤整个 Registry。
		// --project/--global：按已安装 scope 过滤。
		if updateProject || updateGlobal {
			dir := updateDir
			if dir == "" {
				wd, err := os.Getwd()
				if err != nil {
					return fmt.Errorf("getting working directory: %w", err)
				}
				dir = wd
			}
			if len(args) > 0 {
				return updateInstalledNamedForScope(dir, args, updateProject, updateGlobal)
			}
			return updateInstalledSourcesForScope(dir, updateProject, updateGlobal)
		}
		if len(args) > 0 {
			return updateSpecificSkills(args)
		}
		return updateAllSkills()
	},
}

func updateAllSkills() error { return updateSpecificSkills(nil) }

func updateSpecificSkills(names []string) error {
	d, err := updater.DiscoverRegistryTargets(originOptions(), names)
	if err != nil {
		return err
	}
	return updateCollectedTargets(toInstalledUpdateTargets(d), "")
}

// updateProjectSources 只更新 projectDir 下已安装技能反查到的 registry 源。
func updateProjectSources(names []string) error {
	return updateInstalledSourcesFiltered(updateDir, names, true, false)
}

// updateInstalledSources 更新当前项目 + 全局已安装技能对应的源。
func updateInstalledSources(projectDir string) error {
	return updateInstalledSourcesFiltered(projectDir, nil, true, true)
}

// updateInstalledSourcesForScope updates only originals referenced by the
// requested installation scopes.  It is the flag-facing path for --project and
// --global; both true intentionally means the union.
func updateInstalledSourcesForScope(projectDir string, includeProject, includeGlobal bool) error {
	return updateInstalledSourcesFiltered(projectDir, nil, includeProject, includeGlobal)
}

// updateInstalledNamed 按名称过滤已安装源；若无匹配则回退 registry 按名更新。
func updateInstalledNamed(projectDir string, names []string) error {
	targets := collectInstalledUpdateTargets(projectDir, names, true, true)
	if len(targets.gitRepos) == 0 && len(targets.originSkills) == 0 && len(targets.wellKnownSkills) == 0 {
		return updateSpecificSkills(names)
	}
	return updateCollectedTargets(targets, projectDir)
}

// updateInstalledNamedForScope applies named-skill filtering only to the
// requested installation scopes.  Explicit scope flags must not widen into a
// Registry-name update when no installed target matches.
func updateInstalledNamedForScope(projectDir string, names []string, includeProject, includeGlobal bool) error {
	targets := collectInstalledUpdateTargets(projectDir, names, includeProject, includeGlobal)
	return updateCollectedTargets(targets, projectDir)
}

// updateInstalledSourcesFiltered 收集已安装源并更新。
func updateInstalledSourcesFiltered(projectDir string, names []string, includeProject, includeGlobal bool) error {
	targets := collectInstalledUpdateTargets(projectDir, names, includeProject, includeGlobal)
	return updateCollectedTargets(targets, projectDir)
}

// installedUpdateTargets 是已安装技能反查到的可更新对象：
//   - gitRepos：registry 内带 .git 的条目，或 agent 直接链到 source cache 的仓库
//   - originSkills：copy 入库但带 .sm-origin.json 的 registry 技能（需拉 cache 再回写）
//   - orphans：既无 .git 也无 origin 的已装技能名（update 无法刷新，仅提示）
type installedUpdateTargets struct {
	projectLinks    map[string]bool
	skipped         []updater.SkippedTarget
	failures        []error
	gitRepos        []string
	originSkills    []originSkillTarget
	wellKnownSkills []wellKnownSkillTarget
	orphans         []string
}

type originSkillTarget struct {
	skillDir  string
	name      string
	origin    skillOrigin
	regOrigin *registry.SkillOrigin // 非 nil：回写用 registry schema（保留 ref kind/source kind）
}

// wellKnownSkillTarget is a project-installed skill whose lock entry points
// to a Well-Known Source endpoint. It is refreshed by re-fetching the endpoint
// and reinstalling only the locked skill names.
type wellKnownSkillTarget struct {
	name   string
	source string
}

func pullSourceList(sources []string) error {
	// pullSourceList 仅处理纯 git 仓库 pull，不涉及 origin-backed 技能，
	// 也不写项目锁文件，故 projectDir 传空。
	return updateCollectedTargets(installedUpdateTargets{gitRepos: sources}, "")
}

// updateCollectedTargets 执行收集到的更新目标。projectDir 非空时，
// 在 origin-backed 技能回写后刷新项目 skills-lock.json 中对应条目的哈希，
// 保证锁文件与刷新后的内容一致。
func updateCollectedTargets(targets installedUpdateTargets, projectDir string) error {
	var summary updateSummary
	if updatePreview {
		return previewUpdate(targets)
	}
	for _, skip := range targets.skipped {
		fmt.Fprintf(updateLog(), "SKIPPED: %s (%s)\n", skip.Name, skip.Class)
		summary.Skipped++
	}
	for _, failure := range targets.failures {
		fmt.Fprintln(os.Stderr, "ERROR:", failure)
		summary.Errors++
	}
	summary.add(updateGitTargets(targets.gitRepos))

	var rewritten []string
	// origin-backed skills：按 Source+Ref 分组 → 刷新 cache → 回写 registry。
	// 回写后刷新项目 skills-lock.json 中对应条目的 computedHash，避免
	// update 拉取新内容后锁文件哈希过期。
	if len(targets.originSkills) > 0 {
		groups := updater.GroupOriginTargets(toOriginTargets(targets.originSkills))
		fmt.Fprintf(updateLog(), "Refreshing %d origin-backed skill group(s)\n", len(groups))
		// 一次性快照包级目录配置，避免并发刷新时读取可变全局变量产生数据竞争。
		opts := originOptions()
		var outcomes []originGroupOutcome
		if len(groups) > 1 {
			outcomes = refreshOriginGroupsConcurrently(groups, opts)
		}
		var refreshed []updater.OriginTarget
		for i, g := range groups {
			var res updater.GroupResult
			var err error
			if len(groups) > 1 {
				res, err = outcomes[i].res, outcomes[i].err
			} else {
				res, err = updater.RefreshOriginGroup(g, opts)
			}
			u, s, e, written := reportOriginGroupResult(g, res, err)
			rewritten = append(rewritten, written...)
			summary.addCounts(u, s, e)
			// 组刷新无错误且非 pinned 时，即使本次未重写原件（u == 0，例如
			// tracking 源 commit 与原件内容均未变化），项目内指向该原件的
			// symlink 仍可能已被替换，需要刷新项目锁文件哈希。
			if e == 0 && !res.Pinned && !g.IsPinned() {
				for _, target := range g.Targets {
					if targets.projectLinks[target.SkillDir] {
						refreshed = append(refreshed, target)
					}
				}
			}
		}
		if projectDir != "" && len(refreshed) > 0 {
			res := updater.RefreshProjectLock(projectDir, refreshed)
			reportLockRefresh(res)
			if res.Err != nil {
				summary.Errors++
			}
		}
	}

	// Well-Known Source skills: their Registry originals deliberately have
	// no git/origin metadata, so refresh through the project lock source.
	if len(targets.wellKnownSkills) > 0 {
		summary.add(updateWellKnownTargets(targets.wellKnownSkills, projectDir))
	}

	// orphan：无法更新，提示重装以写入 origin。
	if len(targets.orphans) > 0 {
		warnOrphans(targets.orphans)
		summary.Errors += len(targets.orphans)
	}

	// 历史清理只在本次更新全部成功之后进行：任一组失败都跳过，
	// 避免失败场景下删掉可用于回滚的快照；范围限定为本次真正写入的技能。
	pruneHistory(rewritten, summary.Errors > 0)

	if updateJSON {
		if err := json.NewEncoder(os.Stdout).Encode(summary); err != nil {
			return err
		}
	}
	if targets.empty() {
		fmt.Fprintln(updateLog(), "No installed skills with updatable sources found; nothing to update")
		fmt.Fprintln(updateLog(), "  Tip: sm update refreshes the entire Registry by default")
		return nil
	}

	fmt.Fprintf(updateLog(), "\nSummary: %d updated, %d pinned/skipped, %d errors\n", summary.Updated, summary.Skipped, summary.Errors)
	if summary.Errors > 0 {
		return fmt.Errorf("%d error(s) during update", summary.Errors)
	}
	return nil
}

// updateGitTargets 并发 pull 纯 git 仓库，返回更新汇总。
func updateGitTargets(gitRepos []string) updateSummary {
	var summary updateSummary
	if len(gitRepos) == 0 {
		return summary
	}
	repos := make([]namedRepo, 0, len(gitRepos))
	for _, src := range gitRepos {
		repos = append(repos, namedRepo{path: src, label: src, skillRel: skillRelFromPath(RegistryDir, src)})
	}
	fmt.Fprintf(updateLog(), "Updating %d git source(s)\n", len(repos))
	for _, r := range pullReposConcurrently(repos) {
		switch {
		case r.skipped:
			summary.Skipped++
		case r.ok:
			summary.Updated++
		default:
			summary.Errors++
		}
	}
	return summary
}

// updateWellKnownTargets 重新拉取 Well-Known Source 并重装锁定技能名。
func updateWellKnownTargets(skills []wellKnownSkillTarget, projectDir string) updateSummary {
	var summary updateSummary
	groups := groupWellKnownSkills(skills)
	fmt.Fprintf(updateLog(), "Refreshing %d Well-Known Source group(s)\n", len(groups))
	for source, names := range groups {
		fmt.Fprintf(updateLog(), "Updating Well-Known Source %s ... ", source)
		if err := installSkillsWithOutput(updateLog(), source, nil, names, false, true, projectDir); err != nil {
			fmt.Fprintf(updateLog(), "ERROR: %v\n", err)
			summary.Errors += len(names)
			continue
		}
		fmt.Fprintf(updateLog(), "OK (%d skill(s))\n", len(names))
		summary.Updated += len(names)
	}
	return summary
}

// warnOrphans 打印无法更新的 orphan 技能提示。
func warnOrphans(orphans []string) {
	fmt.Fprintf(os.Stderr, "\n%d skill(s) cannot be updated (no git metadata and no .sm-origin.json):\n", len(orphans))
	for _, name := range orphans {
		fmt.Fprintf(os.Stderr, "  - %s\n", name)
	}
	fmt.Fprintf(os.Stderr, "  Tip: reinstall from source to record origin, e.g. sm install <source> -s %s\n", orphans[0])
}

// empty 报告是否没有任何可更新的目标。
func (t installedUpdateTargets) empty() bool {
	return len(t.gitRepos) == 0 && len(t.originSkills) == 0 &&
		len(t.wellKnownSkills) == 0 && len(t.orphans) == 0 && len(t.failures) == 0 && len(t.skipped) == 0
}

func groupWellKnownSkills(skills []wellKnownSkillTarget) map[string][]string {
	groups := make(map[string][]string)
	for _, skill := range skills {
		groups[skill.source] = append(groups[skill.source], skill.name)
	}
	return groups
}

// toOriginTargets 把 cmd 的已安装候选转成 updater 的刷新目标。
// 优先使用 registry schema（regOrigin）；否则按旧 skillOrigin 兼容规则推断。
func toOriginTargets(skills []originSkillTarget) []updater.OriginTarget {
	targets := make([]updater.OriginTarget, 0, len(skills))
	for _, s := range skills {
		origin := toRegistryOrigin(s.origin)
		if s.regOrigin != nil {
			origin = *s.regOrigin
		}
		targets = append(targets, updater.OriginTarget{Name: s.name, SkillDir: s.skillDir, Origin: origin})
	}
	return targets
}

// originOptions 把 cmd 的目录注入更新模块（模块不读 cmd 全局变量）。
func originOptions() updater.Options {
	return updater.Options{RegistryDir: RegistryDir, DataDir: DataDir}
}

// refreshedTargets 返回本次成功写入的刷新目标（排除失败项），
// 供“Registry 已更新但 Copy 实体未跟随”的提示使用。
func refreshedTargets(targets []updater.OriginTarget, failures []updater.TargetFailure) []updater.OriginTarget {
	if len(targets) == 0 {
		return nil
	}
	failed := make(map[string]bool, len(failures))
	for _, f := range failures {
		failed[f.SkillDir] = true
	}
	out := make([]updater.OriginTarget, 0, len(targets))
	for _, t := range targets {
		if failed[t.SkillDir] {
			continue
		}
		out = append(out, t)
	}
	return out
}

// printOriginFailures 输出技能级失败诊断（整组保持旧内容）。
func printOriginFailures(failures []updater.TargetFailure) {
	seen := map[string]bool{}
	for _, f := range failures {
		msg := f.Err.Error()
		if seen[msg] {
			continue
		}
		seen[msg] = true
		fmt.Fprintf(os.Stderr, "warning: source update aborted; no Registry originals changed: %s\n", msg)
	}
}

// originGroupOutcome 保存单个 origin 组的刷新结果，供主协程按原顺序输出。
type originGroupOutcome struct {
	res updater.GroupResult
	err error
}

// refreshOriginGroupsConcurrently 并发刷新多个 origin 组（最多 8 个 worker），
// 结果按组索引写回预分配切片；不输出任何内容，保证输出顺序由调用方控制。
func refreshOriginGroupsConcurrently(groups []updater.OriginGroup, opts updater.Options) []originGroupOutcome {
	outcomes := make([]originGroupOutcome, len(groups))
	concurrency.RunIndexed(len(groups), 8, func(i int) {
		outcomes[i].res, outcomes[i].err = updater.RefreshOriginGroup(groups[i], opts)
	})
	return outcomes
}

// refreshOriginGroup 刷新一组同 source+ref 的技能并输出结果。
func refreshOriginGroup(g updater.OriginGroup, opts updater.Options) (updated, skipped, errors int, written []string) {
	res, err := updater.RefreshOriginGroup(g, opts)
	return reportOriginGroupResult(g, res, err)
}

// reportOriginGroupResult 按确定性顺序输出单组刷新结果。
// 组级错误（cache/pull/状态检查）计整组 errors；技能级失败计入 errors；
// pinned 计为 skipped。业务由 internal/updater 执行，输出留在 cmd。
func reportOriginGroupResult(g updater.OriginGroup, res updater.GroupResult, err error) (updated, skipped, errors int, written []string) {
	label := g.Source
	if g.Ref != "" {
		label += "@" + g.Ref
	}
	fmt.Fprintf(updateLog(), "Updating origin %s ... ", label)

	if err != nil {
		fmt.Fprintf(updateLog(), "ERROR: %v\n", err)
		return 0, 0, len(g.Targets), nil
	}
	printOriginFailures(res.Failures)
	refreshed := refreshedTargets(g.Targets, res.Failures)
	// 一次扫描所有全局+项目技能目录，避免在技能循环里重复 Lstat 全部工具目录。
	var copyIdx copyInstallIndex
	if len(refreshed) > 0 {
		copyIdx = buildCopyInstallIndex()
	}
	for _, t := range refreshed {
		// 只有本次真正写入的技能才进入历史清理范围。
		written = append(written, t.Name)
		// Registry 内容更新不会传播到 --copy 实体：仅对成功写入的技能提示。
		warnCopyInstallsStaleWith(copyIdx, t.Name)
	}
	errN := len(res.Failures)

	if res.Pinned {
		if errN > 0 {
			fmt.Fprintf(updateLog(), "SKIPPED(pinned) rewrote %d, failed %d at %s\n", res.Written, errN, shortHash(res.CommitAfter))
		} else {
			fmt.Fprintf(updateLog(), "SKIPPED: pinned at %s (rewrote %d)\n", shortHash(res.CommitAfter), res.Written)
		}
		// pinned 计为 skipped；rewrite 失败另计 errors。
		return 0, len(g.Targets) - errN, errN, written
	}

	if errN > 0 {
		fmt.Fprintf(updateLog(), "ERROR: rewrote %d, failed %d\n", res.Written, errN)
		return res.Written, 0, errN, written
	}
	if res.CommitBefore != res.CommitAfter {
		fmt.Fprintf(updateLog(), "OK (%s → %s), rewrote %d skill(s)\n", shortHash(res.CommitBefore), shortHash(res.CommitAfter), res.Written)
	} else {
		fmt.Fprintf(updateLog(), "OK (already up to date), rewrote %d skill(s)\n", res.Written)
	}
	return res.Written, 0, 0, written
}

// rewriteOriginSkills 从 cacheDir 原子回写一组 Registry 原件（由 updater 执行），
// 返回（成功数、失败数）。失败时整组保持旧内容；成功后提示 copy 实体可能过期。
func rewriteOriginSkills(cacheDir string, skills []originSkillTarget) (okN, errN int) {
	if len(skills) == 0 {
		return 0, 0
	}
	written, failures := updater.RewriteOriginTargets(cacheDir, toOriginTargets(skills), originOptions())
	printOriginFailures(failures)
	if written > 0 {
		idx := buildCopyInstallIndex()
		for _, s := range skills {
			warnCopyInstallsStaleWith(idx, s.name)
		}
	}
	return written, len(failures)
}

// toRegistryOrigin 把 cmd 层旧 skillOrigin 转成 registry.SkillOrigin。
// 旧 schema 无 source_kind/ref_kind，按 ReadOrigin 的兼容规则推断：
// source 非空 → git；ref 空 → default-branch；ref 非空 → pinned（RefUnknown 使 IsPinned true）。
func toRegistryOrigin(o skillOrigin) registry.SkillOrigin {
	ro := registry.SkillOrigin{
		Source:  o.Source,
		Ref:     o.Ref,
		SubPath: o.RelPath,
		Commit:  o.Commit,
	}
	if ro.SubPath == "" {
		ro.SubPath = "."
	}
	if ro.Source == "" {
		return ro
	}
	if ro.SourceKind == "" {
		ro.SourceKind = registry.SourceGit
	}
	if ro.RefKind == registry.RefUnknown {
		if ro.Ref == "" {
			ro.RefKind = registry.RefDefaultBranch
		}
		// 非空 ref：保留 RefUnknown（IsPinned() 返回 true，不前进）。
	}
	return ro
}

// refreshProjectLockAfterUpdate 在 origin-backed 技能被回写后，刷新项目
// skills-lock.json 中同名条目的 computedHash（以及 ref）。仅更新已存在的条目；
// 锁文件不存在或无对应条目时静默跳过；错误只打印 warning，不改变退出码。
func refreshProjectLockAfterUpdate(projectDir string, skills []originSkillTarget) {
	reportLockRefresh(updater.RefreshProjectLock(projectDir, toOriginTargets(skills)))
}
func reportLockRefresh(res updater.LockResult) {
	if res.Err != nil {
		fmt.Fprintf(os.Stderr, "warning: refreshing skills-lock.json: %v\n", res.Err)
	}
	// 部分成功也要如实呈现：Err 只降级为 warning，已持久化的条目照常报告。
	if res.Updated > 0 {
		fmt.Fprintf(updateLog(), "Refreshed %d lockfile entr%s in skills-lock.json\n", res.Updated, pluralEntry(res.Updated))
	}
}

// pluralEntry 返回 "y"/"ies" 以配合刷新计数输出。
func pluralEntry(n int) string {
	if n == 1 {
		return "y"
	}
	return "ies"
}

// updateInPlaceInstalls 就地刷新项目 projectDir 下的 Copy Install 实体：
//   - Link Install（symlink）跳过（它已跟随 registry，无独立内容可刷）。
//   - Copy Install（普通目录）读其 .sm-origin.json，用 source cache 覆盖自身内容，
//     并刷新 origin 的 commit。source cache 缺失则报错并指向 `sm update`（不触网）。
//
// 该路径不修改 registry。底层复用 replaceSkillDir / writeSkillOrigin / cachedGitSource。
// inPlaceCopyTarget 是一处可就地刷新的 Copy Install 实体：
// entityDir 是 agent 目录里的 copy 实体路径（写回目标）；name 仅用于显示。
type inPlaceCopyTarget struct {
	entityDir string
	name      string
	origin    skillOrigin
}

func updateInPlaceInstalls(projectDir string) error {
	// 1) 扫描项目级 agent 目录，收集带 origin 的 copy 实体；统计跳过的 symlink。
	targets, skippedLinks, missingOrigin := collectInPlaceCopyTargets(projectDir)
	if updatePreview {
		var changes []updateAction
		for _, target := range targets {
			changes = append(changes, updateAction{target.entityDir, "refresh-copy"})
		}
		return printUpdateActions(changes)
	}

	if len(targets) == 0 {
		fmt.Fprintf(updateLog(), "No Copy Install entities to refresh in %s\n", projectDir)
		if skippedLinks > 0 {
			fmt.Fprintf(updateLog(), "  (skipped %d Link Install(s); use `sm update` to refresh the registry)\n", skippedLinks)
		}
		if missingOrigin > 0 {
			fmt.Fprintf(updateLog(), "  (%d install(s) without origin cannot be refreshed in place)\n", missingOrigin)
		}
		return finishCopyUpdate(0, 0, 0, skippedLinks, missingOrigin)
	}

	// 2) 按 source+ref 分组，逐组拉 cache 并回写。
	type groupKey struct{ source, ref string }
	groups := map[groupKey][]inPlaceCopyTarget{}
	order := []groupKey{}
	for _, tgt := range targets {
		k := groupKey{tgt.origin.Source, tgt.origin.Ref}
		if _, seen := groups[k]; !seen {
			order = append(order, k)
		}
		groups[k] = append(groups[k], tgt)
	}

	updated, failed, missingCache := 0, 0, 0
	for _, k := range order {
		// offline=true：cache 不在就报错，绝不发起网络 clone（D4 "不触网"语义）。
		cacheDir, err := cachedGitSource(k.source, k.ref, true)
		if err != nil {
			missingCache += len(groups[k])
			fmt.Fprintf(os.Stderr, "  ERROR: %s\n", err)
			fmt.Fprintf(os.Stderr, "         run `sm update` (without --in-place) to rebuild the source cache first.\n")
			continue
		}
		commit := gitHeadHash(cacheDir)
		for _, tgt := range groups[k] {
			if refreshInPlaceTarget(tgt, cacheDir, commit) {
				updated++
			} else {
				failed++
			}
		}
	}

	fmt.Fprintf(updateLog(), "\nSummary: %d refreshed, %d failed, %d missing cache", updated, failed, missingCache)
	if skippedLinks > 0 {
		fmt.Fprintf(updateLog(), ", %d link installs skipped", skippedLinks)
	}
	if missingOrigin > 0 {
		fmt.Fprintf(updateLog(), ", %d without origin", missingOrigin)
	}
	fmt.Fprintln(updateLog())
	return finishCopyUpdate(updated, failed, missingCache, skippedLinks, missingOrigin)
}

// refreshInPlaceTarget 用 source cache 覆盖单个 copy 实体并回写 origin
// （更新 commit），成功打印 ✓ 并返回 true；失败打印 warning 并返回 false。
func refreshInPlaceTarget(tgt inPlaceCopyTarget, cacheDir, commit string) bool {
	src := cacheDir
	if tgt.origin.RelPath != "" && tgt.origin.RelPath != "." {
		src = filepath.Join(cacheDir, tgt.origin.RelPath)
	}
	if _, err := os.Stat(src); err != nil {
		fmt.Fprintf(os.Stderr, "  warning: %s origin path %q missing in cache: %v\n", tgt.name, tgt.origin.RelPath, err)
		return false
	}
	// 覆盖 copy 实体内容（replaceSkillDir 会先清掉带入的旧 origin）。
	if _, err := replaceSkillDir(src, tgt.entityDir, false); err != nil {
		fmt.Fprintf(os.Stderr, "  warning: refresh %s: %v\n", tgt.name, err)
		return false
	}
	// 重新写 origin（更新 commit），使后续 in-place 仍可追踪。
	tgt.origin.Commit = commit
	if err := writeSkillOrigin(tgt.entityDir, tgt.origin); err != nil {
		fmt.Fprintf(os.Stderr, "  warning: origin write %s: %v\n", tgt.name, err)
		return false
	}
	fmt.Fprintf(updateLog(), "  ✓ %s → %s\n", tgt.name, tgt.entityDir)
	return true
}

// collectInPlaceCopyTargets 扫描项目级 agent 目录，收集带 origin 的
// Copy Install 实体，并统计跳过的 Link Install（symlink）与无 origin 实体。
func collectInPlaceCopyTargets(projectDir string) (targets []inPlaceCopyTarget, skippedLinks, missingOrigin int) {
	for _, t := range tool.AllTools() {
		d := tool.GetProjectSkillDir(t, projectDir)
		if d == "" {
			continue
		}
		entries, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range entries {
			link := filepath.Join(d, e.Name())
			info, err := os.Lstat(link)
			if err != nil {
				continue
			}
			if info.Mode()&os.ModeSymlink != 0 {
				// Link Install：就地刷新无意义，跳过。
				skippedLinks++
				continue
			}
			if !info.IsDir() {
				continue
			}
			origin, ok := readSkillOrigin(link)
			if !ok {
				// 无 origin（本地源入库等）→ 无法就地刷新。
				missingOrigin++
				continue
			}
			targets = append(targets, inPlaceCopyTarget{entityDir: link, name: e.Name(), origin: origin})
		}
	}
	return targets, skippedLinks, missingOrigin
}

// gitPullRepo 对单个仓库执行前置检查与 git pull --ff-only：
//   - detached HEAD → skipped=true（钉在固定 commit，不执行 pull）；
//   - 工作区有本地改动 → 报错，要求先 commit/stash；
//   - 否则执行 pull 并返回输出。
func gitPullRepo(repo namedRepo) (output []byte, err error, skipped bool) {
	if detached, detachedErr := gitDetached(repo.path); detachedErr != nil {
		return nil, detachedErr, false
	} else if detached {
		return nil, nil, true
	}
	if dirty, statusErr := gitDirty(repo.path); statusErr != nil {
		return nil, statusErr, false
	} else if dirty {
		return nil, fmt.Errorf("local changes present; commit or stash them first"), false
	}
	pullCmd := exec.Command("git", "-C", repo.path, "pull", "--ff-only")
	output, err = pullCmd.CombinedOutput()
	return output, err, false
}

// rollbackIfLintFails 在 pull 更新了 commit 且引入 lint 错误时，把仓库
// git reset --hard 回滚到 beforeHash。返回（可能改写的）错误与回滚标记；
// 无回滚发生时返回 (nil, false)。
func rollbackIfLintFails(repo namedRepo, beforeHash string, commitChanged, beforeLintErrors bool) (error, bool) {
	if !commitChanged || beforeLintErrors {
		return nil, false
	}
	reg := registry.New(RegistryDir)
	if !reg.LintSkill(repo.skillRel).HasErrors() {
		return nil, false
	}
	resetOutput, resetErr := exec.Command("git", "-C", repo.path, "reset", "--hard", beforeHash).CombinedOutput()
	if resetErr != nil {
		return fmt.Errorf("updated skill failed validation; rollback failed: %v: %s", resetErr, resetOutput), false
	}
	return fmt.Errorf("updated skill failed validation; rolled back to %s", shortHash(beforeHash)), true
}

// printPullOutcome 序列化输出单个仓库的 pull 结果（由 outMu 保护调用）。
func printPullOutcome(outMu *sync.Mutex, repo namedRepo, skipped, ok bool, err error, output []byte, commitChanged bool, beforeHash string, beforeScore, afterScore *registry.SkillScore) {
	outMu.Lock()
	defer outMu.Unlock()
	if skipped {
		fmt.Fprintf(updateLog(), "SKIPPED: pinned at %s\n", shortHash(beforeHash))
	} else if ok {
		fmt.Fprint(updateLog(), "OK")
		if commitChanged && beforeScore != nil && afterScore != nil {
			printScoreDelta(repo.label, beforeScore, afterScore)
		}
		fmt.Fprintln(updateLog())
	} else {
		fmt.Fprintf(updateLog(), "ERROR: %v\n%s\n", err, string(output))
	}
}

// copyInstallIndex 是一次性扫描得到的“非 symlink 已安装技能实体”索引：
// skillName → 该技能在全局/项目 agent 目录中的实体路径。
// 让 warnCopyInstallsStale 在技能循环外只扫描目录一次，而不是每个技能都
// 遍历全部工具目录并重复 Lstat。
type copyInstallIndex struct {
	byName map[string][]string
}

// buildCopyInstallIndex 收集并去重存在的全局 + 项目技能目录，只读一次目录项。
func buildCopyInstallIndex() copyInstallIndex {
	idx := copyInstallIndex{byName: make(map[string][]string)}
	seenDir := make(map[string]bool)
	scan := func(dir string) {
		if dir == "" || seenDir[dir] {
			return
		}
		seenDir[dir] = true
		entries, err := os.ReadDir(dir)
		if err != nil {
			return // 目录不存在或不可读：该 scope 未安装
		}
		for _, e := range entries {
			p := filepath.Join(dir, e.Name())
			info, err := os.Lstat(p)
			if err != nil || info.Mode()&os.ModeSymlink != 0 {
				continue // symlink（Link Install）不在提示范围内
			}
			idx.byName[e.Name()] = append(idx.byName[e.Name()], p)
		}
	}
	// 全局
	for _, t := range tool.AllTools() {
		if t.SkillDir != "" {
			scan(tool.GetGlobalSkillDir(t))
		}
	}
	// 当前项目
	if wd, err := os.Getwd(); err == nil {
		for _, t := range tool.AllTools() {
			scan(tool.GetProjectSkillDir(t, wd))
		}
	}
	return idx
}

// warnCopyInstallsStale 提示：registry 已更新，但 agent 目录里若是 --copy
// 实体目录则不会自动同步，需重装或改用 symlink。
// 单技能便捷入口：自行构建一次索引（批量调用请用 warnCopyInstallsStaleWith）。
func warnCopyInstallsStale(skillName string) {
	warnCopyInstallsStaleWith(buildCopyInstallIndex(), skillName)
}

// warnCopyInstallsStaleWith 用预构建索引输出单个技能的 --copy 提示。
func warnCopyInstallsStaleWith(idx copyInstallIndex, skillName string) {
	paths := idx.byName[skillName]
	if len(paths) == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "  note: %q was installed with --copy in %d location(s); registry updated but copies were not rewritten:\n", skillName, len(paths))
	for _, p := range paths {
		fmt.Fprintf(os.Stderr, "    - %s\n", p)
	}
	fmt.Fprintf(os.Stderr, "    reinstall without --copy (symlink) or re-run install --copy to refresh agent dirs\n")
}

// collectInstalledUpdateTargets 扫描已安装技能，收集 git 仓库与 origin-backed registry 技能。
func collectInstalledUpdateTargets(projectDir string, names []string, includeProject, includeGlobal bool) installedUpdateTargets {
	discovered, diagnostics := updater.DiscoverInstalledTargets(discoveryOptions(projectDir, names, includeProject, includeGlobal))
	for _, diag := range diagnostics {
		if diag.Op != "eval-symlink" {
			discovered.Failures = append(discovered.Failures, fmt.Errorf("%s %s: %w", diag.Op, diag.Path, diag.Err))
		}
	}
	return toInstalledUpdateTargets(discovered)
}

// discoveryOptions 把 cmd 的目录与 scope 注入发现模块（模块不读 cmd 全局变量）。
func discoveryOptions(projectDir string, names []string, includeProject, includeGlobal bool) updater.DiscoverOptions {
	return updater.DiscoverOptions{
		Options:        originOptions(),
		ProjectDir:     projectDir,
		Names:          names,
		IncludeProject: includeProject,
		IncludeGlobal:  includeGlobal,
	}
}

// toInstalledUpdateTargets 把发现结果转换成 cmd 的执行结构。发现与分类单源在
// internal/updater，保留来源的完整 schema。
func toInstalledUpdateTargets(d updater.DiscoveredTargets) installedUpdateTargets {
	targets := installedUpdateTargets{
		projectLinks: d.ProjectLinks, gitRepos: d.GitRepos,
		orphans: d.Orphans, failures: d.Failures, skipped: d.Skipped,
	}
	if len(d.Origins) > 0 {
		for _, o := range d.Origins {
			targets.originSkills = append(targets.originSkills, originSkillTarget{
				skillDir:  o.SkillDir,
				name:      o.Name,
				origin:    legacySkillOrigin(o.Metadata),
				regOrigin: &o.Origin,
			})
		}
	}
	for _, w := range d.WellKnownSkills {
		targets.wellKnownSkills = append(targets.wellKnownSkills, wellKnownSkillTarget{name: w.Name, source: w.Source})
	}
	return targets
}

// collectInstalledSources 兼容旧测试/调用：只返回 git 仓库路径。
func collectInstalledSources(projectDir string, names []string, includeProject, includeGlobal bool) []string {
	return collectInstalledUpdateTargets(projectDir, names, includeProject, includeGlobal).gitRepos
}

// pathInside 判断 path（解析符号链接后）是否位于 root 目录之内。
// 实现单源在 updater.PathInside；cmd 保留兼容委托供 cache/status 调用。
func pathInside(path, root string) bool {
	return updater.PathInside(path, root)
}

// nearestGitRepo 从 path（解析符号链接后）逐级向上查找最近的含 .git 目录，
// 但不得越过任一 root（roots 经符号链接规范化后作为上界）。命中返回该仓库路径。
// 实现单源在 updater.NearestGitRepo；cmd 保留兼容委托供 cache/status 调用。
func nearestGitRepo(path string, roots ...string) string {
	return updater.NearestGitRepo(path, roots...)
}

// projectInstalledSources 扫描 projectDir 下所有工具的项目级技能目录，
// 收集指向 RegistryDir 内的符号链接所对应的 git 源目录（去重）。
func projectInstalledSources(projectDir string) []string {
	seen := map[string]bool{}
	var sources []string
	for _, t := range tool.AllTools() {
		dir := tool.GetProjectSkillDir(t, projectDir)
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue // 项目未安装该工具的技能
		}
		for _, e := range entries {
			link := filepath.Join(dir, e.Name())
			if !symlink.IsSymlink(link) || (!symlink.PointInside(link, RegistryDir) && !symlink.PointInside(link, filepath.Join(DataDir, "sources"))) {
				continue
			}
			target, err := filepath.EvalSymlinks(link)
			if err != nil {
				continue
			}
			repo := nearestGitRepo(target, RegistryDir, filepath.Join(DataDir, "sources"))
			if repo != "" && !seen[repo] {
				seen[repo] = true
				sources = append(sources, repo)
			}
		}
	}
	return sources
}

// 一次更新的汇总：成功、跳过、失败计数。

type updateSummary struct {
	Updated int `json:"updated"`
	Skipped int `json:"skipped"`
	Errors  int `json:"errors"`
}

// add 累加另一份汇总的计数。
func (s *updateSummary) add(o updateSummary) {
	s.addCounts(o.Updated, o.Skipped, o.Errors)
}

// addCounts 累加三项计数。
func (s *updateSummary) addCounts(updated, skipped, errors int) {
	s.Updated += updated
	s.Skipped += skipped
	s.Errors += errors
}

// gitRepoDirs 遍历注册表的 skills/mcp 子树，返回所有含 .git 子目录的
// 绝对路径（即所有 git 管理的注册表条目）。
func gitRepoDirs(registryDir string) []string {
	var repos []string
	for _, root := range []string{
		filepath.Join(registryDir, "skills"),
		filepath.Join(registryDir, "mcp"),
	} {
		filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() && d.Name() == ".git" {
				repos = append(repos, filepath.Dir(path))
				return filepath.SkipDir
			}
			return nil
		})
	}
	return repos
}

// pullResult 是单次 git pull 的结果。
type pullResult struct {
	label         string // human-friendly name (repo dir or skill name)
	ok            bool
	before        *registry.SkillScore // pull 前评分；nil 表示非 skill 或评分失败
	after         *registry.SkillScore // pull 后评分
	commitChanged bool                 // git rev-parse HEAD 前后是否不同
	rolledBack    bool                 // 更新后校验失败且已恢复旧 commit
	skipped       bool                 // 固定在 detached HEAD，不自动更新
}

// pullReposConcurrently 并发执行 `git -C <repo> pull --ff-only`。
// git pull 是网络+I/O 密集型，并发能显著缩短墙上时间；
// worker 数上限 8 以避免压垮主机或触发远端限流。
func pullReposConcurrently(repos []namedRepo) []pullResult {
	if len(repos) == 0 {
		return nil
	}

	var (
		mu      sync.Mutex
		results = make([]pullResult, len(repos))
		outMu   sync.Mutex // 序列化进度输出，避免行交错
	)

	// pull 执行单个仓库的 git pull。
	pull := func(i int) {
		repo := repos[i]

		outMu.Lock()
		fmt.Fprintf(updateLog(), "Updating %s ... ", repo.label)
		outMu.Unlock()

		beforeHash := gitHeadHash(repo.path)
		var beforeScore *registry.SkillScore
		beforeLintErrors := false
		if repo.skillRel != "" {
			reg := registry.New(RegistryDir)
			beforeScore = reg.ScoreSkill(repo.skillRel)
			beforeLintErrors = reg.LintSkill(repo.skillRel).HasErrors()
		}

		output, err, skipped := gitPullRepo(repo)

		ok := err == nil && !skipped
		commitChanged := ok && beforeHash != "" && gitHeadHash(repo.path) != beforeHash
		var afterScore *registry.SkillScore
		rolledBack := false
		if repo.skillRel != "" && ok {
			reg := registry.New(RegistryDir)
			afterScore = reg.ScoreSkill(repo.skillRel)
			if rbErr, rb := rollbackIfLintFails(repo, beforeHash, commitChanged, beforeLintErrors); rbErr != nil {
				err, rolledBack, ok = rbErr, rb, false
			}
		}

		printPullOutcome(&outMu, repo, skipped, ok, err, output, commitChanged, beforeHash, beforeScore, afterScore)

		mu.Lock()
		results[i] = pullResult{
			label:         repo.label,
			ok:            ok,
			before:        beforeScore,
			after:         afterScore,
			commitChanged: commitChanged,
			rolledBack:    rolledBack,
			skipped:       skipped,
		}
		mu.Unlock()
	}

	// 并发上限：git pull 是 I/O+网络密集型，允许真实并行，但封顶 8，
	// 避免压垮主机或触发远端限流（封顶逻辑由 RunIndexed 内部处理）。
	concurrency.RunIndexed(len(repos), 8, pull)
	return results
}

// namedRepo 把仓库路径与展示标签配对，供并发 puller 使用。
type namedRepo struct {
	path     string
	label    string
	skillRel string // 相对 <registry>/skills 的路径（如 "global/my-skill"）；空表示非 skill（如 MCP）
}

// skillRelFromPath 在 repoPath 位于 <registry>/skills 子树且含 SKILL.md 时，
// 返回相对路径（如 "global/my-skill"）；否则返回 ""。
// 用于评分：只有 skill 才有 SKILL.md 可评，MCP 不评。
func skillRelFromPath(registryDir, repoPath string) string {
	skillsRoot := filepath.Join(registryDir, "skills")
	rel, err := filepath.Rel(skillsRoot, repoPath)
	if err != nil || strings.HasPrefix(rel, "..") {
		return ""
	}
	if _, err := os.Stat(filepath.Join(repoPath, "SKILL.md")); err != nil {
		return ""
	}
	return rel
}

// updateGitRepos 发现并拉取 registryDir 下所有 git 管理的仓库。
// 导出供测试使用；生产路径走 updateAllSkills（先应用范围过滤）。
func updateGitRepos(registryDir string) (updateSummary, error) {
	dirs := gitRepoDirs(registryDir)
	repos := make([]namedRepo, len(dirs))
	for i, d := range dirs {
		repos[i] = namedRepo{path: d, label: d, skillRel: skillRelFromPath(registryDir, d)}
	}
	results := pullReposConcurrently(repos)
	var summary updateSummary
	for _, r := range results {
		if r.skipped {
			summary.Skipped++
		} else if r.ok {
			summary.Updated++
		} else {
			summary.Errors++
		}
	}
	return summary, nil
}

// gitDetached 判断仓库是否处于 detached HEAD（updater.IsDetached 的 cmd 门面）。
func gitDetached(repoPath string) (bool, error) {
	return updater.IsDetached(repoPath)
}

// gitDirty 判断仓库是否有未提交的本地改动（updater.IsDirty 的 cmd 门面）。
func gitDirty(repoPath string) (bool, error) {
	return updater.IsDirty(repoPath)
}

// shortHash 把完整 hash 截短为 12 字符前缀，用于日志展示。
func shortHash(hash string) string {
	if len(hash) > 12 {
		return hash[:12]
	}
	return hash
}

// gitHeadHash 返回 repoPath 的当前 HEAD commit hash（updater.HeadHash 的 cmd 门面）。
// git 缺失或非 git 仓库时返回 ""。
func gitHeadHash(repoPath string) string {
	return updater.HeadHash(repoPath)
}

// printScoreDelta 把 update 前后的评分变化格式化输出到 stdout。
// 仅在 commit 实际变化时调用。下降时加 ⚠，并列出扣分项 note。
func printScoreDelta(label string, before, after *registry.SkillScore) {
	delta := after.Total - before.Total
	sign := "+"
	if delta < 0 {
		sign = ""
	}
	marker := " "
	if delta < 0 {
		marker = "⚠"
	}
	fmt.Fprintf(updateLog(), "  %s Score: %d → %d (%s%d)", marker, before.Total, after.Total, sign, delta)
	if len(after.Notes) > 0 && delta < 0 {
		fmt.Fprintf(updateLog(), "  [%s]", strings.Join(after.Notes, ", "))
	}
}

// pruneHistory 在更新/回滚事务成功后按用户配置清理历史快照。
// 仅当配置里显式开启自动清理才动作；失败场景或清理自身出错只提示，
// 不改变命令退出码，也不影响已完成的内容写入。
// 清理提示一律写 stderr：即使当前命令没开 --json（如 rollback --json），
// stdout 也必须保持纯 JSON。
func pruneHistory(names []string, updateFailed bool) {
	if updateFailed || len(names) == 0 {
		return
	}
	cfg, err := history.LoadRetention(DataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: history retention config: %v\n", err)
		return
	}
	if !cfg.Automatic {
		return
	}
	report, err := history.Prune(DataDir, names, cfg, true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: history cleanup: %v\n", err)
	}
	if report.Removed > 0 {
		fmt.Fprintf(os.Stderr, "Pruned %d history snapshot(s), freed %d bytes\n", report.Removed, report.Freed)
	}
}

func init() {
	updateCmd.Flags().BoolVar(&updateJSON, "json", false, "Print a JSON summary or preview")
	updateCmd.Flags().BoolVar(&updatePreview, "dry-run", false, "List local update targets without fetching or writing")
	updateCmd.Flags().BoolVarP(&updateGlobal, "global", "g", false, "Only update Registry Skills referenced by global installs")
	updateCmd.Flags().BoolVarP(&updateProject, "project", "p", false, "Only update Registry Skills referenced by project installs")
	updateCmd.Flags().BoolVarP(&updateYes, "yes", "y", false, "Skip prompts")
	updateCmd.Flags().StringVar(&updateDir, "dir", "",
		"Project root for installed-skill scan (default: current directory)")

	updateCmd.Flags().BoolVar(&updateInPlace, "in-place", false, "Refresh project Copy Install entities in place from their origin (no registry change)")
	rootCmd.AddCommand(updateCmd)
}
