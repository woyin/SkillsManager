// cmd/rm.go 实现 `sm rm`：删除 Registry 原件（ADR 0017）。默认拒绝在仍有
// 已知项目/全局引用时删除并列出引用；--force 先清理所有已知 Link Installs 与
// lock entries 再删除原件。仅删 Installed Skill 请用 `sm uninstall`。

package cmd

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/woyin/skills-manager/internal/lifecycle"
	"github.com/woyin/skills-manager/internal/lockfile"
	"github.com/woyin/skills-manager/internal/registry"
	"github.com/woyin/skills-manager/internal/symlink"
	"github.com/woyin/skills-manager/internal/tool"
)

var (
	rmFlags   = newSpecialFlags()
	rmIsMCP   bool
	rmAll     bool
	rmAgents  []string
	rmSkills  []string
	rmYes     bool
	rmProject bool   // --project: 仅项目级（默认项目+全局）
	rmDir     string // --dir: 项目根
	rmForce   bool   // --force: 强制删除 Registry 原件，先清理所有已知引用
)

var rmCmd = &cobra.Command{
	Use:     "rm <name> [category]",
	Aliases: []string{"remove", "r"},
	Short:   "Remove a Registry original after reference checks",
	Long: `Remove a skill original from the Registry (ADR 0017). Refuses while any known
project or global installation references the original, and lists those
references. Use --force to remove all known installs and lock entries first,
then delete the original. Inaccessible historical projects are reported.

To remove only the Installed Skill (keeping the Registry original), use
` + "`sm uninstall <name>`" + ` instead.

Examples:
  sm rm my-skill
  sm rm my-skill --force
  sm rm --agent claude my-skill
  sm rm --all
  sm rm cloudflare --mcp
`,
	Args: cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if rmIsMCP {
			if len(args) == 0 {
				return fmt.Errorf("MCP name required")
			}
			return removeMCP(args[0])
		}

		if rmAll {
			return removeAll()
		}

		// --agent 模式：只清 agent 目录链接（兼容旧行为）
		if len(rmAgents) > 0 {
			return removeFromAgents(args)
		}

		if len(args) == 0 {
			return fmt.Errorf("skill name required")
		}

		name := args[0]
		return removeSkill(name, args)
	},
}

func removeMCP(name string) error {
	reg := registry.New(RegistryDir)
	if err := reg.RemoveMCP(name); err != nil {
		return fmt.Errorf("removing MCP: %w", err)
	}
	fmt.Printf("✓ Removed MCP %q\n", name)
	return nil
}

func removeAll() error {
	reg := registry.New(RegistryDir)
	skills, err := reg.ListSkills()
	if err != nil {
		return fmt.Errorf("listing skills: %w", err)
	}

	if !rmYes {
		count := 0
		for _, names := range skills {
			count += len(names)
		}
		fmt.Printf("This will remove %d skill(s) and all their symlinks. Continue? [y/N]: ", count)
		var answer string
		fmt.Scanln(&answer)
		if answer != "y" && answer != "Y" {
			fmt.Println("Aborted.")
			return nil
		}
	}

	// 批量场景只扫一次：预先收集所有待清理目录并建 canonical target -> links
	// 索引，避免每个技能重复 WalkDir + EvalSymlinks（O(S²)）。
	dirs := rmAllScanDirs()
	index := symlink.BuildIndex(dirs)

	removed := 0
	var lockNames []string
	for category, names := range skills {
		for _, name := range names {
			skillPath, _ := reg.GetSkillPath(name, category, "")
			if skillPath != "" {
				if links, err := index.FindPointingTo(skillPath); err == nil {
					for _, link := range links {
						os.Remove(link)
					}
				}
				// also remove same-name entries (copy installs)
				for _, dir := range dirs {
					os.RemoveAll(filepath.Join(dir, name))
				}
			}
			// 单条删除失败不影响其余条目清理。
			reg.RemoveSkill(name, category, "")
			lockNames = append(lockNames, name)
			removed++
		}
	}
	// 循环外一次写回 skills-lock.json（O(S) 而非 O(S²) 读写）。
	removeFromProjectLockMany(lockNames)

	fmt.Printf("✓ Removed %d skill(s)\n", removed)
	return nil
}

// rmAllScanDirs 收集所有工具的扫描目录（去重），供批量清理复用。
func rmAllScanDirs() []string {
	var dirs []string
	seen := make(map[string]bool)
	for _, t := range tool.AllTools() {
		for _, dir := range rmScanDirs(t) {
			if dir == "" || seen[dir] {
				continue
			}
			seen[dir] = true
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

func removeFromAgents(args []string) error {
	targetTools := tool.ToolsByNames(rmAgents)
	if len(targetTools) == 0 {
		return fmt.Errorf("no matching agents found for: %v", rmAgents)
	}

	skillsToRemove := rmSkills
	if len(args) > 0 && len(skillsToRemove) == 0 {
		skillsToRemove = args
	}

	removed := 0

	for _, t := range targetTools {
		for _, agentDir := range rmScanDirs(t) {
			entries, err := os.ReadDir(agentDir)
			if err != nil {
				continue
			}

			for _, entry := range entries {
				name := entry.Name()
				if !matchSkillFilter(name, skillsToRemove) {
					continue
				}
				linkPath := filepath.Join(agentDir, name)
				if err := os.RemoveAll(linkPath); err == nil {
					fmt.Printf("  ✓ Removed %s from %s\n", name, t.Name)
					removed++
				}
			}
		}
	}

	fmt.Printf("\n✓ Removed %d skill(s) from %d agent(s)\n", removed, len(targetTools))
	return nil
}

// matchSkillFilter 判断技能名是否命中过滤列表；列表为空或含 "*" 时全部命中。
func matchSkillFilter(name string, filters []string) bool {
	if len(filters) == 0 {
		return true
	}
	for _, s := range filters {
		if s == "*" || s == name {
			return true
		}
	}
	return false
}

// removeSkill 卸装并在无引用时删 registry 原件。
func removeSkill(name string, args []string) error {
	// ADR 0017: sm rm = 删除 Registry 原件。先检查全局引用（DB 枚举所有已知项目），
	// 有引用则拒绝并列出（除非 --force）。--force 清所有已知链接与 lock entries。
	// 保留旧 --agent / --project 路径用于兼容"仅卸装"语义。
	if !rmForce && len(args) == 1 {
		return removeRegistryOriginal(name)
	}
	if rmForce {
		return removeRegistryOriginal(name)
	}
	return removeSkillLegacy(name, args)
}

// removeRegistryOriginal 实现 ADR 0017 的 `sm rm <name>`：删除 Registry 原件。
//   - 解析全局唯一 name（不存在 → 报错）；
//   - 枚举所有已知 project/global 安装引用（DB + 文件系统扫描）；
//   - 有引用且未 --force → 拒绝并列出引用路径；
//   - --force → 先清所有可访问链接与 lock entries，报告不可访问项目，再删原件。
func removeRegistryOriginal(name string) error {
	reg := registry.New(RegistryDir)
	res, err := reg.ResolveUniqueSkill(name)
	if err != nil {
		// 不在 registry：清理任何残留安装（兼容旧行为：仅卸装无原件的技能）。
		if _, ok := err.(*registry.NameNotFoundError); ok {
			// 无原件清理分支：同样只读一次索引。
			removed := cleanupInstallsByName(name, knownProjectPaths())
			if removed == 0 {
				return fmt.Errorf("skill %q is not in the registry and no installs found", name)
			}
			fmt.Printf("✓ Cleaned %d install(s) of %q (no registry original)\n", removed, name)
			return nil
		}
		return err
	}

	// 命令生命周期只读一次项目索引，供引用检查、强制清理与不可访问项目报告复用。
	known := knownProjectPaths()

	// 枚举引用：DB 已知项目 + 全局 agent 目录。
	refs := listRegistryReferences(name, res.Path, known)

	if len(refs) > 0 && !rmForce {
		fmt.Fprintf(os.Stderr, "Cannot remove %q: %d known install(s) still reference it:\n", name, len(refs))
		for _, r := range refs {
			fmt.Fprintf(os.Stderr, "  - %s\n", r)
		}
		fmt.Fprintf(os.Stderr, "Run `sm rm %s --force` to remove all known installs and the registry original.\n", name)
		return fmt.Errorf("skill %q is still referenced by %d install(s)", name, len(refs))
	}

	// --force 或无引用：清理所有可访问链接 + lock entries。
	if rmForce && len(refs) > 0 {
		fmt.Printf("Force-removing %q: cleaning %d known install(s) first...\n", name, len(refs))
	}
	removed := cleanupInstallsByName(name, known)
	if removed > 0 {
		fmt.Printf("  Cleaned %d install location(s).\n", removed)
	}
	if rmForce {
		reportInaccessibleProjects(name, known)
	}

	// 删除 Registry 原件。
	if err := reg.RemoveSkill(name, res.Category, ""); err != nil {
		return fmt.Errorf("removing registry original: %w", err)
	}
	fmt.Printf("✓ Removed registry original %q (category: %s)\n", name, res.Category)
	return nil
}

// reportInaccessibleProjects 在 --force 删除前报告已知但当前不可访问的
// 历史项目（ADR 0017）：这些项目里可能残留指向该原件的安装，sm 无法访问确认。
// 报告仅 Stat 传入的已知项目路径，不重复读取项目索引。
func reportInaccessibleProjects(skillName string, knownProjects []string) {
	var inaccessible []string
	for _, known := range knownProjects {
		if _, statErr := os.Stat(known); statErr != nil {
			inaccessible = append(inaccessible, known)
		}
	}
	if len(inaccessible) == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "⚠ %d historical project(s) are inaccessible; installs of %q there cannot be verified/cleaned:\n", len(inaccessible), skillName)
	for _, path := range inaccessible {
		fmt.Fprintf(os.Stderr, "  - %s\n", path)
	}
	fmt.Fprintln(os.Stderr, "  If those projects return, run `sm uninstall --project --dir <path>` to remove stale installs.")
}

// listRegistryReferences 枚举所有已知引用 skillName/skillPath 的安装位置。
// 覆盖：已知项目（调用方已读一次索引）+ 全局 agent 目录 + 当前项目。
func listRegistryReferences(skillName, skillPath string, knownProjects []string) []string {
	set, errs := lifecycle.CollectReferences(skillName, skillPath, lifecycle.CollectOptions{
		ProjectDir:    rmProjectDir(),
		Tools:         tool.AllTools(),
		KnownProjects: knownProjects,
	})
	for _, err := range errs {
		fmt.Fprintf(os.Stderr, "warning: %v\n", err)
	}
	return set.Paths
}

// cleanupInstallsByName 删除所有可访问项目/全局中 skillName 的安装条目，
// 并清理对应 lock entries。返回清理的数量。knownProjects 由调用方复用同一份索引。
func cleanupInstallsByName(skillName string, knownProjects []string) int {
	res := lifecycle.CleanupInstalls(skillName, lifecycle.CleanupOptions{
		ProjectDir:    rmProjectDir(),
		IncludeGlobal: true,
		Tools:         tool.AllTools(),
		KnownProjects: knownProjects,
		ExtraDirs:     eveSubagentSkillDirsFor(rmProjectDir()),
	})
	for _, err := range res.Failures {
		fmt.Fprintf(os.Stderr, "warning: %v\n", err)
	}
	for _, path := range res.Inaccessible {
		fmt.Fprintf(os.Stderr, "warning: inaccessible install path during cleanup: %s\n", path)
	}
	return res.Removed
}

// projectIndexReadHook 在每次读取项目索引时调用；仅测试用于计数读取次数，
// 生产路径保持 nil。它不改变 knownProjectPaths 的签名、返回值或告警。
var projectIndexReadHook func()

// knownProjectPaths 返回 DB 中记录的已知项目路径（含当前项目）。
// 索引不可访问时返回 nil，但必须提示“引用可能不完整”，不能假称无引用；
// 空索引是正常状态，不提示。退出码与删除策略不变。
func knownProjectPaths() []string {
	if projectIndexReadHook != nil {
		projectIndexReadHook()
	}
	var paths []string
	db, err := openDB()
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: project index unavailable (%v); reference list may be incomplete\n", err)
		return nil
	}
	projects, perr := db.GetAllProjects()
	db.Close()
	if perr != nil {
		fmt.Fprintf(os.Stderr, "warning: reading project index (%v); reference list may be incomplete\n", perr)
		return nil
	}
	for _, p := range projects {
		paths = append(paths, p.Path)
	}
	return paths
}

// removeSkillLegacy 保留旧"卸装+条件删除"行为，供 --agent/--project 兼容路径。
func removeSkillLegacy(name string, args []string) error {
	reg := registry.New(RegistryDir)
	special := rmFlags.Resolve()

	category := ""
	if len(args) > 1 {
		category = args[1]
	}

	skillPath, _ := reg.GetSkillPath(name, category, special)

	// 1) 卸装：清默认范围内 agent 目录中的同名条目。
	uninstalled := uninstallFromAgentDirs(name, skillPath)

	// Eve 子代理目录（agent/subagents/<name>/skills）不在 tool.AllTools() 的
	// 扫描范围内，单独清理，对齐 npx skills remove 对 Eve 子代理的覆盖。
	uninstalled += uninstallFromEveDirs(name, skillPath)

	// 卸装成功后，同步移除 skills-lock.json 条目（保持锁文件一致）。
	if uninstalled > 0 {
		removeFromProjectLock(name)
	}

	return finishSkillRemoval(reg, name, category, special, skillPath, uninstalled)
}

// uninstallFromAgentDirs 清空默认范围内所有 agent 目录中的同名条目，
// 以及（若 skillPath 已知）指向 registry 原件的其它名字链接（极少见）。
// 返回移除的条目数。
func uninstallFromAgentDirs(name, skillPath string) int {
	uninstalled := 0
	for _, t := range tool.AllTools() {
		for _, dir := range rmScanDirs(t) {
			removeEntry(filepath.Join(dir, name), &uninstalled, "  Uninstalled: %s\n")
		}
		if skillPath != "" {
			uninstalled += removePointingTo(t, skillPath)
		}
	}
	return uninstalled
}

// uninstallFromEveDirs 清空 Eve 子代理目录中的同名条目。返回移除数。
func uninstallFromEveDirs(name, skillPath string) int {
	uninstalled := 0
	for _, dir := range eveSubagentSkillDirs() {
		linkPath := filepath.Join(dir, name)
		if _, err := os.Lstat(linkPath); err != nil {
			continue
		}
		if skillPath != "" {
			links, _ := symlink.FindPointingTo(dir, skillPath)
			for _, link := range links {
				os.Remove(link)
				fmt.Printf("  Removed symlink: %s\n", link)
				uninstalled++
			}
		}
		if err := os.RemoveAll(linkPath); err == nil {
			fmt.Printf("  Uninstalled: %s\n", linkPath)
			uninstalled++
		}
	}
	return uninstalled
}

// removePointingTo 移除 t 的扫描目录中指向 skillPath 的链接。返回移除数。
func removePointingTo(t tool.Tool, skillPath string) int {
	removed := 0
	for _, dir := range rmScanDirs(t) {
		links, _ := symlink.FindPointingTo(dir, skillPath)
		for _, link := range links {
			os.Remove(link)
			fmt.Printf("  Removed symlink: %s\n", link)
			removed++
		}
	}
	return removed
}

// removeEntry 删除 path（存在时），成功打印 message 并递增 counter。
func removeEntry(path string, counter *int, message string) bool {
	if _, err := os.Lstat(path); err != nil {
		return false
	}
	if err := os.RemoveAll(path); err == nil {
		fmt.Printf(message, path)
		(*counter)++
		return true
	}
	return false
}

// finishSkillRemoval 决定 registry 原件的去留：有其它引用则保留，否则删除。
func finishSkillRemoval(reg *registry.Registry, name, category, special, skillPath string, uninstalled int) error {
	// 若 registry 中还有其它 agent 引用该原件，则保留 registry。
	if skillPath != "" {
		if remaining := countReferencesTo(skillPath, name); remaining > 0 {
			fmt.Printf("✓ Uninstalled skill %q (%d agent link(s) remain elsewhere; registry kept)\n", name, remaining)
			return nil
		}
		if err := reg.RemoveSkill(name, category, special); err != nil {
			// 已卸装但 registry 删除失败：报告但不回滚卸装。
			return fmt.Errorf("uninstalled from agents, but removing registry original failed: %w", err)
		}
		fmt.Printf("✓ Removed skill %q (uninstalled %d, registry original deleted)\n", name, uninstalled)
		return nil
	}

	// 无 registry 原件：仅卸装。
	if uninstalled == 0 {
		return fmt.Errorf("skill %q not found in agent dirs or registry", name)
	}
	fmt.Printf("✓ Uninstalled skill %q (%d location(s); no registry original)\n", name, uninstalled)
	return nil
}

// countReferencesTo 统计仍指向 skillPath 或同名的 agent 安装条目数（全工具、全局+项目）。
func countReferencesTo(skillPath, name string) int {
	count := 0
	for _, t := range tool.AllTools() {
		dirs := []string{tool.GetGlobalSkillDir(t)}
		if pd := tool.GetProjectSkillDir(t, rmProjectDir()); pd != "" {
			dirs = append(dirs, pd)
		}
		for _, dir := range dirs {
			linkPath := filepath.Join(dir, name)
			if _, err := os.Lstat(linkPath); err == nil {
				count++
				continue
			}
			if skillPath != "" {
				links, _ := symlink.FindPointingTo(dir, skillPath)
				count += len(links)
			}
		}
	}
	return count
}

// eveSubagentSkillDirs discovers Eve subagent skill directories under
// <projectDir>/agent/subagents/*/skills and returns their absolute paths.
// npx skills remove scans these directories too; sm install --subagent writes
// into them, so rm must clean them to avoid leaving stale installs behind.
func eveSubagentSkillDirs() []string {
	projectDir := rmProjectDir()
	return eveSubagentSkillDirsFor(projectDir)
}

// eveSubagentSkillDirsFor returns Eve subagent skill dirs under projectDir.
func eveSubagentSkillDirsFor(projectDir string) []string {
	if projectDir == "" {
		return nil
	}
	subagentsRoot := filepath.Join(projectDir, "agent", "subagents")
	entries, err := os.ReadDir(subagentsRoot)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		sd := filepath.Join(subagentsRoot, e.Name(), "skills")
		if info, err := os.Stat(sd); err == nil && info.IsDir() {
			dirs = append(dirs, sd)
		}
	}
	return dirs
}

// rmScanDirs 返回应清理的技能目录：默认项目+全局；--project 仅项目。
// specialFlags 的 --global 表示 registry 分类，不收窄扫目录。
func rmScanDirs(t tool.Tool) []string {
	return lifecycle.ScanDirs(t, lifecycle.ScanOptions{
		ProjectDir:    rmProjectDir(),
		IncludeGlobal: !rmProject,
	})
}

func rmProjectDir() string {
	if rmDir != "" {
		return rmDir
	}
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return wd
}

// removeFromProjectLock deletes a skill entry from the project's
// skills-lock.json (if present), keeping the lockfile in sync after an
// uninstall. 实际的读写由 lifecycle.RemoveLockEntry 执行。
func removeFromProjectLock(name string) {
	dir := rmProjectDir()
	if dir == "" {
		return
	}
	if err := lifecycle.RemoveLockEntry(dir, name); err != nil {
		fmt.Fprintf(os.Stderr, "warning: removing %q from skills-lock.json: %v\n", name, err)
	}
}

// removeFromProjectLockMany 批量删除 skills-lock.json 条目：一次 Load、
// 一次写回；锁文件不存在时不做任何事。错误只告警，不中断清理。
func removeFromProjectLockMany(names []string) {
	if len(names) == 0 {
		return
	}
	dir := rmProjectDir()
	if dir == "" {
		return
	}
	lm := lockfile.NewManager(dir)
	if !lm.Exists() {
		return
	}
	if err := lm.RemoveMany(names); err != nil {
		fmt.Fprintf(os.Stderr, "warning: removing %d skill(s) from skills-lock.json: %v\n", len(names), err)
	}
}

func init() {
	rmFlags.Bind(rmCmd, "Remove from")
	rmCmd.Flags().BoolVar(&rmIsMCP, "mcp", false, "Remove MCP server definition")
	rmCmd.Flags().BoolVar(&rmAll, "all", false, "Shorthand for --skill '*' --agent '*' -y")
	rmCmd.Flags().StringArrayVarP(&rmAgents, "agent", "a", nil, "Remove from specific agents (use '*' for all)")
	rmCmd.Flags().StringArrayVarP(&rmSkills, "skill", "s", nil, "Specify skills to remove (use '*' for all)")
	rmCmd.Flags().BoolVarP(&rmYes, "yes", "y", false, "Skip confirmation prompts")
	rmCmd.Flags().BoolVar(&rmProject, "project", false,
		"Only clean project-level installs (./<agent>/skills)")
	rmCmd.Flags().StringVar(&rmDir, "dir", "", "Project root (default: current dir)")
	rmCmd.Flags().BoolVar(&rmForce, "force", false, "Force-remove the Registry original: clean all known Link Installs and lock entries first")

	rootCmd.AddCommand(rmCmd)
}
