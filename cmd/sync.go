package cmd

import (
	"encoding/json"
	"fmt"
	"github.com/spf13/cobra"
	"github.com/woyin/skills-manager/internal/portable"
)

func init() {
	syncCmd := &cobra.Command{Use: "sync", Short: "Transfer selected Registry skills and profiles offline"}
	for _, op := range []string{"export", "import"} {
		var names, profiles []string
		var apply, asJSON bool
		c := &cobra.Command{Use: op + " <bundle.json>", Args: cobra.ExactArgs(1), Short: "Preview " + op + " or write with --apply", RunE: func(cmd *cobra.Command, args []string) error {
			var changes []portable.Change
			if op == "export" {
				b, err := portable.Collect(RegistryDir, ProfilesDir, names, profiles)
				if err != nil {
					return err
				}
				for _, s := range b.Skills {
					changes = append(changes, portable.Change{Path: "skills/" + s.Category + "/" + s.Name, Action: op})
				}
				for _, p := range b.Profiles {
					changes = append(changes, portable.Change{Path: "profiles/" + p.Name + ".json", Action: op})
				}
				if err = b.Export(args[0], apply); err != nil {
					return err
				}
			} else {
				b, err := portable.Read(args[0])
				if err != nil {
					return err
				}
				changes, err = b.Import(RegistryDir, ProfilesDir, apply)
				if err != nil {
					return err
				}
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"operation": op, "applied": apply, "bundle": args[0], "changes": changes})
			}
			if !apply {
				fmt.Fprintln(cmd.OutOrStdout(), "Preview only. Use --apply to write.")
			}
			for _, change := range changes {
				fmt.Fprintln(cmd.OutOrStdout(), change.Action, change.Path)
			}
			return nil
		}}
		c.Flags().BoolVar(&apply, "apply", false, "Write the proposed changes")
		c.Flags().BoolVar(&asJSON, "json", false, "Print machine-readable changes")
		if op == "export" {
			c.Flags().StringArrayVarP(&names, "skill", "s", nil, "Select a Registry skill (repeatable)")
			c.Flags().StringArrayVar(&profiles, "profile", nil, "Select a profile and its skills (repeatable)")
		}
		syncCmd.AddCommand(c)
	}
	rootCmd.AddCommand(syncCmd)
}
