// cmd/restore.go 实现 `sm restore`：从备份还原（还原前自动创建 pre-restore 备份）。

package cmd

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/woyin/skills-manager/internal/backup"
)

var restoreLatest bool

var restoreCmd = &cobra.Command{
	Use:   "restore [name]",
	Short: "Restore from a backup",
	Long: `Restore SkillsManager configuration from a backup.
Creates an automatic pre-restore backup before restoring.`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		m := backup.New(DataDir, RegistryDir, ProfilesDir)

		var info *backup.BackupInfo
		var err error

		if restoreLatest {
			info, err = m.FindLatest()
			if err != nil {
				return fmt.Errorf("finding latest backup: %w", err)
			}
		} else if len(args) > 0 {
			info, err = m.FindByName(args[0])
			if err != nil {
				return fmt.Errorf("finding backup: %w", err)
			}
		} else {
			return fmt.Errorf("specify backup name or use --latest")
		}

		asJSON, _ := cmd.Flags().GetBool("json")
		preview, _ := cmd.Flags().GetBool("dry-run")
		if preview {
			paths, err := m.Preview(info.Path)
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"backup": info.Name, "applied": false, "targets": paths})
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Preview only. Files to restore:")
			for _, path := range paths {
				fmt.Fprintln(cmd.OutOrStdout(), path)
			}
			return nil
		}
		if !asJSON {
			fmt.Printf("Restoring from: %s\n", info.Name)
		}

		if err := m.Restore(info.Path); err != nil {
			return fmt.Errorf("restore failed: %w", err)
		}

		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"backup": info.Name, "applied": true})
		}
		fmt.Println("✓ Configuration restored successfully")
		fmt.Println("  (A pre-restore backup was created automatically)")

		return nil
	},
}

func init() {
	restoreCmd.Flags().BoolVar(&restoreLatest, "latest", false, "Restore from the most recent backup")

	restoreCmd.Flags().Bool("dry-run", false, "Verify the archive and list targets without writing")
	restoreCmd.Flags().Bool("json", false, "Print JSON result")
	rootCmd.AddCommand(restoreCmd)
}
