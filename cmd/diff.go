package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/woyin/skills-manager/internal/drift"
	"github.com/woyin/skills-manager/internal/project"
)

func init() {
	rootCmd.AddCommand(newDiffCommand())
}

func newDiffCommand() *cobra.Command {
	var dir string
	var asJSON, check bool
	command := &cobra.Command{
		Use:          "diff",
		Short:        "Compare installed project skills with their recorded baselines",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			projectDir, err := project.ResolveProjectDir(dir)
			if err != nil {
				return err
			}
			abs, err := filepath.Abs(projectDir)
			if err != nil {
				return err
			}
			report, err := drift.Inspect(cmd.Context(), abs, projectDir, dbPath(), RegistryDir)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				err = json.NewEncoder(out).Encode(report)
			} else {
				err = writeDiff(out, report)
			}
			if err != nil {
				return err
			}
			if check && report.HasIssues() {
				return fmt.Errorf("project skill differences found")
			}
			return nil
		},
	}
	command.Flags().StringVar(&dir, "dir", "", "Project directory (default current directory)")
	command.Flags().BoolVar(&asJSON, "json", false, "Output JSON")
	command.Flags().BoolVar(&check, "check", false, "Exit with status 1 for differences or unverifiable skills")
	return command
}

func writeDiff(out io.Writer, report drift.Report) error {
	if _, err := fmt.Fprintf(out, "Project: %s\n", report.Project); err != nil {
		return err
	}
	if len(report.Skills) == 0 {
		_, err := fmt.Fprintln(out, "No tracked project skills found.")
		return err
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "SKILL\tSTATUS\tBASELINE\tSOURCE\tVERSION\tEXPECTED HASH\tACTUAL HASH\tPATH\tDETAIL")
	for _, skill := range report.Skills {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", skill.Name, skill.Status, skill.Baseline, skill.Source, skill.Version, skill.ExpectedHash, skill.ActualHash, skill.Path, skill.Detail)
	}
	return w.Flush()
}
