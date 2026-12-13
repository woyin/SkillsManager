package cmd

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"github.com/woyin/skills-manager/internal/history"
	"github.com/woyin/skills-manager/internal/registry"
	"github.com/woyin/skills-manager/internal/updater"
)

var (
	pruneJSON, pruneApply        bool
	pruneMaxVersions             int
	pruneMaxBytes                int64
	retentionJSON, retentionAuto bool
	retentionVersions            int
	retentionBytes               int64
)

func init() {
	var listJSON, rollbackJSON, apply bool
	list := &cobra.Command{Use: "history <skill>", Args: cobra.ExactArgs(1), Short: "List saved Registry versions for a skill", RunE: func(c *cobra.Command, args []string) error {
		v, err := history.List(DataDir, args[0])
		if err != nil {
			return err
		}
		if listJSON {
			return json.NewEncoder(c.OutOrStdout()).Encode(v)
		}
		if len(v) == 0 {
			fmt.Fprintln(c.OutOrStdout(), "No saved versions.")
		}
		for _, entry := range v {
			fmt.Fprintln(c.OutOrStdout(), entry.ID, entry.Saved.Format("2006-01-02 15:04:05"), entry.Source, entry.Commit)
		}
		return nil
	}}
	list.Flags().BoolVar(&listJSON, "json", false, "Print JSON history")
	rollback := &cobra.Command{Use: "rollback <skill> <id>", Args: cobra.ExactArgs(2), Short: "Preview or apply a saved Registry skill version", RunE: func(c *cobra.Command, args []string) error {
		name, id := args[0], args[1]
		source, err := history.Resolve(DataDir, name, id)
		if err != nil {
			return err
		}
		res, err := registry.New(RegistryDir).ResolveUniqueSkill(name)
		if err != nil {
			return err
		}
		current, err := history.Hash(res.Path)
		if err != nil {
			return err
		}
		if apply && current != id {
			_, err = updater.Apply([]updater.Target{{Name: name, SourceDir: source, Destination: res.Path}}, updater.Hooks{Copy: func(src, dst string) error { return os.CopyFS(dst, os.DirFS(src)) }, Validate: func(t updater.Target, stage string) error {
				if e := history.Verify(stage, id); e != nil {
					return e
				}
				saved, e := history.Save(DataDir, name, t.Destination)
				if e != nil {
					return e
				}
				if saved != current {
					return fmt.Errorf("skill changed during rollback")
				}
				return nil
			}})
			if err != nil {
				return err
			}
			// 回滚事务成功后同样按用户配置清理；失败只提示，不影响回滚结果。
			pruneHistory([]string{name}, false)
		}
		if rollbackJSON {
			return json.NewEncoder(c.OutOrStdout()).Encode(map[string]any{"skill": name, "from": current, "to": id, "applied": apply})
		}
		if !apply {
			fmt.Fprintln(c.OutOrStdout(), "Preview only. Use --apply to restore this version.")
		}
		fmt.Fprintf(c.OutOrStdout(), "%s: %s -> %s\n", name, current, id)
		return nil
	}}
	rollback.Flags().BoolVar(&rollbackJSON, "json", false, "Print JSON changes")
	rollback.Flags().BoolVar(&apply, "apply", false, "Save current content and restore this version")

	prune := &cobra.Command{Use: "prune [skills...]", Args: cobra.ArbitraryArgs, Short: "Preview or apply saved-version cleanup", Long: `Apply the history retention policy to one skill or to the whole history.

The newest snapshot of each skill is the latest rollback point and is never
removed, even when it alone exceeds a limit. Unreadable or tampered snapshots and
symbolic links are kept. Limits come from <data>/history-retention.json; flags
override them for this run only. Preview is the default: nothing is deleted
without --apply.
`, RunE: func(c *cobra.Command, args []string) error {
		cfg, err := history.LoadRetention(DataDir)
		if err != nil {
			return err
		}
		if c.Flags().Changed("max-versions") {
			cfg.MaxVersions = pruneMaxVersions
		}
		if c.Flags().Changed("max-bytes") {
			cfg.MaxBytes = pruneMaxBytes
		}
		report, err := history.Prune(DataDir, args, cfg, pruneApply)
		if err != nil {
			return err
		}
		if pruneJSON {
			return json.NewEncoder(c.OutOrStdout()).Encode(report)
		}
		verb := "Would remove"
		if pruneApply {
			verb = "Removed"
		}
		for _, e := range report.Entries {
			fmt.Fprintf(c.OutOrStdout(), "%s %s %s (%s, %d bytes)\n", verb, e.Skill, e.ID, e.Reason, e.Bytes)
		}
		if len(report.Entries) == 0 {
			fmt.Fprintf(c.OutOrStdout(), "No snapshots exceed the retention limits (%d kept).\n", report.Kept)
		} else if pruneApply {
			fmt.Fprintf(c.OutOrStdout(), "Removed %d snapshot(s), freed %d bytes; %d kept.\n", report.Removed, report.Freed, report.Kept)
		} else {
			fmt.Fprintf(c.OutOrStdout(), "Preview only. Use --apply to remove %d snapshot(s).\n", len(report.Entries))
		}
		return nil
	}}
	prune.Flags().BoolVar(&pruneJSON, "json", false, "Print JSON cleanup plan")
	prune.Flags().BoolVar(&pruneApply, "apply", false, "Delete the planned snapshots (default: preview)")
	prune.Flags().IntVar(&pruneMaxVersions, "max-versions", 0, "Override the per-skill version limit for this run (0 = unlimited)")
	prune.Flags().Int64Var(&pruneMaxBytes, "max-bytes", 0, "Override the per-skill size limit for this run (0 = unlimited)")

	retention := &cobra.Command{Use: "retention", Args: cobra.NoArgs, Short: "Show or update the history retention policy", Long: `Show the saved-version retention policy, or persist new limits.

Automatic cleanup is off by default. Without flags the current policy is printed;
any flag updates and saves <data>/history-retention.json. 0 means unlimited.
`, RunE: func(c *cobra.Command, args []string) error {
		cfg, err := history.LoadRetention(DataDir)
		if err != nil {
			return err
		}
		changed := false
		if c.Flags().Changed("auto") {
			cfg.Automatic = retentionAuto
			changed = true
		}
		if c.Flags().Changed("max-versions") {
			cfg.MaxVersions = retentionVersions
			changed = true
		}
		if c.Flags().Changed("max-bytes") {
			cfg.MaxBytes = retentionBytes
			changed = true
		}
		if changed {
			if err := history.SaveRetention(DataDir, cfg); err != nil {
				return err
			}
		}
		if retentionJSON {
			return json.NewEncoder(c.OutOrStdout()).Encode(cfg)
		}
		fmt.Fprintf(c.OutOrStdout(), "automatic: %t\nmax-versions: %d\nmax-bytes: %d\nconfig: %s\n",
			cfg.Automatic, cfg.MaxVersions, cfg.MaxBytes, history.RetentionPath(DataDir))
		return nil
	}}
	retention.Flags().BoolVar(&retentionJSON, "json", false, "Print JSON policy")
	retention.Flags().BoolVar(&retentionAuto, "auto", false, "Enable automatic cleanup after successful updates and rollbacks")
	retention.Flags().IntVar(&retentionVersions, "max-versions", 0, "Keep at most N snapshots per skill (0 = unlimited)")
	retention.Flags().Int64Var(&retentionBytes, "max-bytes", 0, "Keep at most N bytes per skill history (0 = unlimited)")

	rootCmd.AddCommand(list, rollback, prune, retention)
}
