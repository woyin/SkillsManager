package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
)

type updateAction struct {
	Target string `json:"target"`
	Action string `json:"action"`
}

func previewUpdate(t installedUpdateTargets) error {
	var plan []updateAction
	for _, s := range t.gitRepos {
		plan = append(plan, updateAction{s, "pull"})
	}
	for _, s := range t.originSkills {
		plan = append(plan, updateAction{s.name, "refresh"})
	}
	for _, s := range t.wellKnownSkills {
		plan = append(plan, updateAction{s.name, "reinstall"})
	}
	for _, s := range t.skipped {
		plan = append(plan, updateAction{s.Name, "skip-" + string(s.Class)})
	}
	for _, s := range t.orphans {
		plan = append(plan, updateAction{s, "error-orphan"})
	}
	for _, e := range t.failures {
		plan = append(plan, updateAction{e.Error(), "error"})
	}
	if err := printUpdateActions(plan); err != nil {
		return err
	}
	if n := len(t.failures) + len(t.orphans); n > 0 {
		return fmt.Errorf("%d error(s) during update preview", n)
	}
	return nil
}
func printUpdateActions(plan []updateAction) error {
	sort.Slice(plan, func(i, j int) bool { return plan[i].Target < plan[j].Target })
	if updateJSON {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"applied": false, "changes": append([]updateAction{}, plan...)})
	}
	fmt.Println("Preview only. Remote changes have not been fetched.")
	for _, a := range plan {
		fmt.Println(a.Action, a.Target)
	}
	return nil
}
