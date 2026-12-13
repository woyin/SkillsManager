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
	rootCmd.AddCommand(list, rollback)
}
