// cmd/backup.go 实现 `sm backup`：创建 tar.gz 备份（数据库 + 注册表 + profiles），
// 可选 --rotate 仅保留最近 N 份。

package cmd

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/woyin/skills-manager/internal/backup"
)

var (
	backupName   string
	backupRotate int
)

var backupCmd = &cobra.Command{
	Use:   "backup",
	Short: "Create a configuration backup",
	Long: `Create a backup of your SkillsManager configuration.
Backups include the database, registry, and profiles.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		m := backup.New(DataDir, RegistryDir, ProfilesDir)

		path, err := m.Backup(backupName)
		if err != nil {
			return fmt.Errorf("backup failed: %w", err)
		}

		asJSON, _ := cmd.Flags().GetBool("json")
		if !asJSON {
			fmt.Printf("✓ Backup created: %s\n", path)
		}

		// Rotate if requested
		if backupRotate > 0 {
			if err := m.Rotate(backupRotate); err != nil {
				return fmt.Errorf("rotation failed: %w", err)
			}
			if !asJSON {
				fmt.Printf("✓ Rotated to %d backups\n", backupRotate)
			}
		}
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"path": path})
		}

		return nil
	},
}

func init() {
	backupCmd.Flags().StringVar(&backupName, "name", "", "Custom backup name (default: auto-generated)")
	backupCmd.Flags().IntVar(&backupRotate, "rotate", 0, "Keep only N most recent backups (0 = no rotation)")

	backupCmd.Flags().Bool("json", false, "Print JSON result")
	rootCmd.AddCommand(backupCmd)
}
