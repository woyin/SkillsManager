// cmd/uninstall.go 实现 `sm uninstall`：按 scope/agent/skill 从代理目录移除
// 由 sm 安装的符号链接（不影响注册表与 profiles）。

package cmd

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/woyin/skills-manager/internal/home"
	"github.com/woyin/skills-manager/internal/lockfile"
	"github.com/woyin/skills-manager/internal/project"
	"github.com/woyin/skills-manager/internal/symlink"
	"github.com/woyin/skills-manager/internal/tool"
)

var (
	uninstallAgents  []string
	uninstallSkills  []string
	uninstallProject bool // 仅项目
	uninstallGlobal  bool // 仅全局
	uninstallDir     string
	uninstallAll     bool
	uninstallYes     bool
)

type uninstallOptions struct {
	homeDir       string
	agents        []string
	skills        []string
	projectOnly   bool
	globalOnly    bool
	projectDir    string
	recordRemoval func(string) error
}

var uninstallCmd = &cobra.Command{
	Use:   "uninstall",
	Short: "Remove installed SkillsManager symlinks from agent dirs",
	Long: `Remove symlinks installed by SkillsManager from agent skill dirs.
Does not remove Registry originals or profiles; to delete a Registry original
(and its known installs) use sm rm <name> instead.

Default scope: project (./<agent>/skills) and global (~/<agent>/skills).
Use --project or --global to narrow. Filter with --agent and --skill.
Use --all -y to remove every SkillsManager symlink in the selected scope.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		projectDir, err := project.ResolveProjectDir(uninstallDir)
		if err != nil {
			return err
		}
		if uninstallAll {
			uninstallAgents = []string{"*"}
			uninstallSkills = []string{"*"}
		}
		if uninstallAll && !uninstallYes {
			return fmt.Errorf("--all requires --yes")
		}
		if uninstallProject && uninstallGlobal {
			return fmt.Errorf("use only one of --project or --global")
		}

		var recordRemoval func(string) error
		if !uninstallGlobal {
			if _, statErr := os.Stat(dbPath()); statErr == nil {
				database, err := openDB()
				if err != nil {
					return err
				}
				defer database.Close()
				recordRemoval = database.RecordUninstall
			} else if !os.IsNotExist(statErr) {
				return statErr
			}
		}
		removed, err := removeInstalledSymlinks(uninstallOptions{recordRemoval: recordRemoval,
			homeDir:     home.Dir(),
			agents:      uninstallAgents,
			skills:      uninstallSkills,
			projectOnly: uninstallProject,
			globalOnly:  uninstallGlobal,
			projectDir:  projectDir,
		})
		if err != nil {
			return err
		}
		if removed == 0 {
			fmt.Println("No installed skills found to remove")
		} else {
			fmt.Printf("✓ Removed %d symlink(s)\n", removed)
		}
		return nil
	},
}

func removeInstalledSymlinks(opts uninstallOptions) (int, error) {
	targetTools := tool.ToolsByNames(opts.agents)
	if len(opts.agents) == 0 {
		targetTools = tool.AllTools()
	}
	if len(targetTools) == 0 {
		return 0, fmt.Errorf("no matching agents found for: %v", opts.agents)
	}

	// 默认项目+全局；--project / --global 收窄
	scanProject := !opts.globalOnly
	scanGlobal := !opts.projectOnly

	removed := 0
	var lockNames []string
	// 批量清锁文件：收集本次删除的 skill 名，循环外一次写回（避免每删一个
	// 链接就 Load+Save 一次 skills-lock.json 的 O(S²) 写放大）。
	defer func() { removeLockfileEntriesMany(opts.projectDir, lockNames) }()
	for _, t := range targetTools {
		var dirs []string
		if scanGlobal && t.GlobalSkillDir != "" {
			dirs = append(dirs, joinGlobalSkillDir(opts.homeDir, t.GlobalSkillDir))
		} else if scanGlobal && t.SkillDir != "" {
			// Legacy tools without an agent-specific global dir fall back to
			// the shared relative SkillDir path (preserves old behavior).
			dirs = append(dirs, filepath.Join(opts.homeDir, t.SkillDir))
		}
		if scanProject {
			if d := tool.GetProjectSkillDir(t, opts.projectDir); d != "" {
				dirs = append(dirs, d)
			}
		}
		for _, dir := range dirs {
			n, names, err := removeSymlinksInDir(dir, opts, scanProject && dir == tool.GetProjectSkillDir(t, opts.projectDir))
			removed += n
			lockNames = append(lockNames, names...)
			if err != nil {
				return removed, err
			}
		}
	}
	return removed, nil
}

// joinGlobalSkillDir resolves an agent-specific global skill directory
// against an explicit homeDir override.  Unlike tool.GetGlobalSkillDir (which
// reads the ambient process home), this keeps uninstall tests and callers
// that pass a scoped HOME deterministic.
func joinGlobalSkillDir(homeDir, dir string) string {
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(homeDir, dir)
}

// isManagedSymlink 判断 linkPath 是否为 SkillsManager 管理的 symlink：
// 指向 registry（Link Install 的标准形态）或 source cache（历史/边缘）。
func isManagedSymlink(linkPath string) bool {
	if !symlink.IsSymlink(linkPath) {
		return false
	}
	return symlink.PointInside(linkPath, RegistryDir) ||
		symlink.PointInside(linkPath, filepath.Join(DataDir, "sources"))
}

// removeSymlinksInDir 移除 dir 下匹配 opts.skills 的受管 symlink。
// 返回移除数与本目录内命中 cleanLockfile 的 skill 名（由调用方批量写回锁
// 文件）；目录不存在返回 (0, nil, nil)。
func removeSymlinksInDir(dir string, opts uninstallOptions, cleanLockfile bool) (int, []string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil, nil
		}
		return 0, nil, err
	}
	removed := 0
	var lockNames []string
	for _, entry := range entries {
		if !matchesAny(entry.Name(), opts.skills) {
			continue
		}
		linkPath := filepath.Join(dir, entry.Name())
		if !isManagedSymlink(linkPath) {
			continue
		}
		if err := os.Remove(linkPath); err != nil {
			return removed, lockNames, err
		}
		fmt.Printf("  Removed: %s\n", linkPath)
		if cleanLockfile {
			lockNames = append(lockNames, entry.Name())
			if opts.recordRemoval != nil {
				if err := opts.recordRemoval(linkPath); err != nil {
					return removed + 1, lockNames, fmt.Errorf("recording removed link: %w", err)
				}
			}
		}
		removed++
	}
	return removed, lockNames, nil
}

// removeLockfileEntriesMany 从项目 skills-lock.json 批量移除技能记录
// （一次 Load、一次写回）。锁文件不存在时不做任何事。
func removeLockfileEntriesMany(projectDir string, skillNames []string) {
	if projectDir == "" || len(skillNames) == 0 {
		return
	}
	lm := lockfile.NewManager(projectDir)
	if !lm.Exists() {
		return
	}
	if err := lm.RemoveMany(skillNames); err != nil {
		fmt.Fprintf(os.Stderr, "warning: removing %d skill(s) from lockfile: %v\n", len(skillNames), err)
	}
}

func matchesAny(name string, filters []string) bool {
	if len(filters) == 0 {
		return true
	}
	for _, filter := range filters {
		if filter == "*" || filter == name {
			return true
		}
	}
	return false
}

func init() {
	uninstallCmd.Flags().StringArrayVarP(&uninstallAgents, "agent", "a", nil, "Target specific agents (use '*' for all)")
	uninstallCmd.Flags().StringArrayVarP(&uninstallSkills, "skill", "s", nil, "Target specific skills (use '*' for all)")
	uninstallCmd.Flags().BoolVar(&uninstallProject, "project", false, "Only project skill dirs (./<agent>/skills)")
	uninstallCmd.Flags().BoolVarP(&uninstallGlobal, "global", "g", false, "Only global skill dirs (~/<agent>/skills)")
	uninstallCmd.Flags().StringVar(&uninstallDir, "dir", "", "Project directory (default: current dir)")
	uninstallCmd.Flags().BoolVar(&uninstallAll, "all", false, "Remove all SkillsManager symlinks from selected scope")
	uninstallCmd.Flags().BoolVarP(&uninstallYes, "yes", "y", false, "Confirm destructive --all uninstall")
	rootCmd.AddCommand(uninstallCmd)
}
