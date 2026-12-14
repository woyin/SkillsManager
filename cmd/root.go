// cmd/root.go 定义 sm 的根命令与全局持久化标志（--registry、--data、--profiles）。
// 这些目录默认位于 ~/.sm/ 下，可被用户覆盖。

package cmd

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/woyin/skills-manager/internal/home"
)

var (
	RegistryDir string
	DataDir     string
	ProfilesDir string
	Version     = "v0.5.0"
)

var rootCmd = &cobra.Command{
	Use:   "sm",
	Short: "SkillsManager — manage AI agent skills and MCP configurations",
	Long:  "A CLI tool for managing AI agent skills (Codex, Claude, Gemini, OpenCode, Hermes, OpenClaw) and MCP server configurations across projects, built around a cross-project personal Skill Registry (sm add → sm install <name> → sm update).",
}

func init() {
	rootCmd.PersistentFlags().StringVar(&RegistryDir, "registry", "", "Registry directory path")
	rootCmd.PersistentFlags().StringVar(&DataDir, "data", "", "Data directory path")
	rootCmd.PersistentFlags().StringVar(&ProfilesDir, "profiles", "", "Profiles directory path")

	rootCmd.Version = Version
	applyDefaultDirs()
}

// applyDefaultDirs 让 --registry、--data、--profiles 的默认值跟随当前的 HOME。
// 本包的 init() 早于测试的 TestMain 执行，那时算出的是用户真实的 ~/.sm；
// cmd 的测试在切换 HOME 之后必须再调用一次，否则安装记录会写进用户真实的数据目录。
func applyDefaultDirs() {
	base := filepath.Join(home.Dir(), ".sm")
	for name, target := range map[string]*string{"registry": &RegistryDir, "data": &DataDir, "profiles": &ProfilesDir} {
		*target = filepath.Join(base, name)
		rootCmd.PersistentFlags().Lookup(name).DefValue = *target
	}
}

// Execute runs the root cobra command and is the entry point for sm. It prints
// any error to stderr and returns it so main can set the exit code.
func Execute() error {
	if err := home.Init(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return err
	}
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return err
	}
	return nil
}
