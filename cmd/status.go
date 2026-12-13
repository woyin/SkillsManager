// cmd/status.go 实现 `sm status`：项目健康一页纸——
// profile、项目/全局已装技能、断链/orphan 问题与修复提示，以及 aivo 状态。

package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/woyin/skills-manager/internal/aivo"
	"github.com/woyin/skills-manager/internal/project"
	"github.com/woyin/skills-manager/internal/registry"
	"github.com/woyin/skills-manager/internal/symlink"
	"github.com/woyin/skills-manager/internal/tool"
)

var statusDir string

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Project health: installed skills, issues, next steps",
	Long: `Show a one-page health view for the current project:

  • Project path and profile (if any)
  • Installed skills in project scope (./<agent>/skills)
  • Global installed skills summary (~/<agent>/skills)
  • Issues: broken symlinks, orphan skills (not updatable)
  • Suggested next commands

Also prints aivo status when installed.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		projectDir, err := project.ResolveProjectDir(statusDir)
		if err != nil {
			return err
		}
		asJSON, _ := cmd.Flags().GetBool("json")
		return renderStatus(cmd.OutOrStdout(), projectDir, asJSON)
	},
}

type skillIssue struct {
	Kind string `json:"kind"` // broken | orphan
	Name string `json:"name"`
	Path string `json:"path"`
	Hint string `json:"hint"`
}

type installedEntry struct {
	Agent string `json:"agent"`
	Scope string `json:"scope"` // project | global
	Name  string `json:"name"`
	Kind  string `json:"kind"` // symlink | copy | broken
	Path  string `json:"path"`
}

// statusCollector 汇总一次 status 扫描的全部产物：按 scope 分桶的安装项、
// 发现的问题（broken/orphan），以及 orphan 去重表。把原 writeProjectStatus
// 内 60 行 scan 闭包捕获的外部状态显式化，使扫描逻辑可独立成方法。
type statusCollector struct {
	project    []installedEntry
	global     []installedEntry
	issues     []skillIssue
	seenOrphan map[string]bool
}

func newStatusCollector() *statusCollector {
	return &statusCollector{seenOrphan: map[string]bool{}}
}

// scan 扫描某个 (工具, 范围, 目录) 下的所有技能条目，分桶归入 project/global，
// 并识别两类问题：broken（符号链接目标缺失）与 orphan（registry 原件既无 .git
// 也无 .sm-origin.json，故无法 update）。orphan 按 skill 名去重，每个只报一次。
func (c *statusCollector) scan(t tool.Tool, scope, dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Name() == ".gitkeep" {
			continue
		}
		linkPath := filepath.Join(dir, e.Name())
		info, err := os.Lstat(linkPath)
		if err != nil {
			continue
		}

		ent := installedEntry{Agent: t.Name, Scope: scope, Name: e.Name(), Path: linkPath}
		c.classifyEntry(&ent, e.Name(), linkPath, info)
		if scope == "project" {
			c.project = append(c.project, ent)
		} else {
			c.global = append(c.global, ent)
		}
	}
}

// classifyEntry 判定条目的种类（symlink/copy/broken）并记录 orphan 等
// 健康问题。
func (c *statusCollector) classifyEntry(ent *installedEntry, name, linkPath string, info os.FileInfo) {
	if info.Mode()&os.ModeSymlink != 0 {
		c.classifySymlink(ent, name, linkPath)
		return
	}
	ent.Kind = "copy"
	// copy install: check registry same name for orphan
	if regPath, _ := registry.New(RegistryDir).FindSkillDir(name); regPath != "" && isOrphanSkillPath(regPath) {
		c.reportOrphan(name, regPath)
	}
}

// classifySymlink 判定 symlink 条目的状态：目标缺失为 broken，
// 指向 registry 且无 git/origin 为 orphan。
func (c *statusCollector) classifySymlink(ent *installedEntry, name, linkPath string) {
	// broken if target missing
	if _, err := os.Stat(linkPath); err != nil {
		ent.Kind = "broken"
		c.issues = append(c.issues, skillIssue{
			Kind: "broken", Name: name, Path: linkPath,
			Hint: "remove with: sm uninstall -s " + name,
		})
		return
	}
	ent.Kind = "symlink"
	// orphan if registry target has no git and no origin
	if !symlink.PointInside(linkPath, RegistryDir) {
		return
	}
	target, err := filepath.EvalSymlinks(linkPath)
	if err != nil || !isOrphanSkillPath(target) {
		return
	}
	c.reportOrphan(name, target)
}

// reportOrphan 记录 orphan 问题（按技能名去重）。
func (c *statusCollector) reportOrphan(name, path string) {
	if c.seenOrphan[name] {
		return
	}
	c.seenOrphan[name] = true
	c.issues = append(c.issues, skillIssue{
		Kind: "orphan", Name: name, Path: path,
		Hint: "reinstall from source to enable update: sm install <source> -s " + name,
	})
}

func writeProjectStatus(out io.Writer, projectDir string) error {
	return renderStatus(out, projectDir, false)
}
func renderStatus(out io.Writer, projectDir string, asJSON bool) error {
	pm := project.NewManager(projectDir)
	config, err := pm.Load()
	if err != nil {
		return fmt.Errorf("loading project config: %w", err)
	}

	if !asJSON {
		fmt.Fprintf(out, "Project: %s\n", projectDir)
		if config.Profile != "" {
			fmt.Fprintf(out, "Profile: %s\n", config.Profile)
		} else {
			fmt.Fprintln(out, "Profile: (none)")
		}
		if len(config.Skills) > 0 {
			fmt.Fprintf(out, "Extra skills (.sm.json): %v\n", config.Skills)
		}
		if len(config.MCP) > 0 {
			fmt.Fprintf(out, "Extra MCP (.sm.json): %v\n", config.MCP)
		}

	}
	// Prefer detected agents for readability; fall back to all tools if none.
	agents := detectAgents()
	if len(agents) == 0 {
		agents = tool.AllTools()
	}

	c := newStatusCollector()
	for _, t := range agents {
		if d := tool.GetProjectSkillDir(t, projectDir); d != "" {
			c.scan(t, "project", d)
		}
		if t.SkillDir != "" || t.GlobalSkillDir != "" {
			c.scan(t, "global", tool.GetGlobalSkillDir(t))
		}
	}

	if asJSON {
		return json.NewEncoder(out).Encode(map[string]any{"project": projectDir, "profile": config.Profile, "skills": append([]string{}, config.Skills...), "mcp": append([]string{}, config.MCP...), "installed": append(append([]installedEntry{}, c.project...), c.global...), "issues": append([]skillIssue{}, c.issues...)})
	}
	writeInstalledTables(out, c)
	writeStatusIssues(out, c.issues)

	fmt.Fprintln(out)
	fmt.Fprintln(out, "Next:")
	fmt.Fprintln(out, "  sm plan                 # preview the Curation Plan (adds/removes)")
	fmt.Fprintln(out, "  sm install <source>     # Direct Install into this project")
	fmt.Fprintln(out, "  sm update               # refresh installed sources")
	fmt.Fprintln(out, "  sm list                 # list installed skills")
	fmt.Fprintln(out, "  sm doctor               # environment check")

	printAivoStatusTo(out)
	return nil
}

// writeInstalledTables 渲染 INSTALLED (project) 明细表与 (global) 汇总计数表。
func writeInstalledTables(out io.Writer, c *statusCollector) {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "INSTALLED (project)")
	fmt.Fprintln(w, "AGENT\tSKILL\tTYPE")
	fmt.Fprintln(w, "-----\t-----\t----")
	if len(c.project) == 0 {
		fmt.Fprintln(w, "(none)\t\t")
	} else {
		sort.Slice(c.project, func(i, j int) bool {
			if c.project[i].Agent != c.project[j].Agent {
				return c.project[i].Agent < c.project[j].Agent
			}
			return c.project[i].Name < c.project[j].Name
		})
		for _, e := range c.project {
			fmt.Fprintf(w, "%s\t%s\t%s\n", e.Agent, e.Name, e.Kind)
		}
	}

	fmt.Fprintln(w)
	fmt.Fprintln(w, "INSTALLED (global summary)")
	fmt.Fprintln(w, "AGENT\tCOUNT")
	fmt.Fprintln(w, "-----\t-----")
	globalCounts := map[string]int{}
	for _, e := range c.global {
		globalCounts[e.Agent]++
	}
	if len(globalCounts) == 0 {
		fmt.Fprintln(w, "(none)\t")
	} else {
		names := make([]string, 0, len(globalCounts))
		for n := range globalCounts {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Fprintf(w, "%s\t%d\n", n, globalCounts[n])
		}
	}
	_ = w.Flush()
}

// writeStatusIssues 渲染 Issues 段：无问题打印 "none"，否则列出每个问题的
// 类型、名称、路径与修复提示。
func writeStatusIssues(out io.Writer, issues []skillIssue) {
	fmt.Fprintln(out)
	if len(issues) == 0 {
		fmt.Fprintln(out, "Issues: none")
		return
	}
	fmt.Fprintf(out, "Issues: %d\n", len(issues))
	for _, iss := range issues {
		fmt.Fprintf(out, "  [%s] %s (%s)\n", iss.Kind, iss.Name, iss.Path)
		if iss.Hint != "" {
			fmt.Fprintf(out, "         → %s\n", iss.Hint)
		}
	}
}

// isOrphanSkillPath reports registry skill abs path with neither .git nor .sm-origin.json.
func isOrphanSkillPath(skillAbs string) bool {
	if nearestGitRepo(skillAbs, RegistryDir) != "" {
		return false
	}
	if _, ok := readSkillOrigin(skillAbs); ok {
		return false
	}
	// only count paths inside registry skills tree
	return pathInside(skillAbs, filepath.Join(RegistryDir, "skills"))
}

func printAivoStatus() {
	printAivoStatusTo(os.Stdout)
}

func printAivoStatusTo(out io.Writer) {
	info := aivo.Detect()
	if !info.Installed {
		return
	}

	fmt.Fprintln(out)
	fmt.Fprintf(out, "aivo: %s (%s)\n", info.Path, info.Version)

	active := aivo.GetActiveKey()
	if active != nil {
		fmt.Fprintf(out, "  Active key: %s → %s\n", active.Name, active.BaseURL)
	}

	stats := aivo.GetStats()
	if stats != nil {
		fmt.Fprintf(out, "  Usage: %s tokens, %d sessions, %d models\n",
			formatTokenCount(stats.TotalTokens), stats.Sessions, stats.Models)
	}
}

func formatTokenCount(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1fB", float64(n)/1_000_000_000)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func init() {
	statusCmd.Flags().Bool("json", false, "Output machine-readable project health")
	statusCmd.Flags().StringVar(&statusDir, "dir", "", "Project directory (default: current dir)")
	rootCmd.AddCommand(statusCmd)
}
