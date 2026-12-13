// cmd/import.go 实现 `sm import`：从 JSON 文件导入配置
// （skills、MCP、profiles、prompts、projects），支持 merge/replace。
//
// 安全契约（skills 类目）：
//   - 每条目必须能重建来源；重建不了就整批失败（含 --replace），绝不清空后才发现；
//   - 重建后的技能名必须与导出记录一致，杜绝“整仓导入”或导入错误技能；
//   - 写入走 registry.Register，重新写入 origin，导入结果可以继续 `sm update`。
// MCP 类目没有 provenance：merge 下没有来源的条目仍按旧语义跳过，但必须显式
// 告警；--replace 下则在 performImport 开始就整批拒绝，避免清空后才发现。

package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/woyin/skills-manager/internal/profile"
	"github.com/woyin/skills-manager/internal/prompt"
	"github.com/woyin/skills-manager/internal/registry"
	"github.com/woyin/skills-manager/internal/sourcecache"
)

var (
	importDryRun  bool
	importMerge   bool
	importReplace bool
)

// errImportSkip 表示该条目无需写入（目标已有同名条目，且没有可重建的来源）。
var errImportSkip = errors.New("import entry skipped")

var importCmd = &cobra.Command{
	Use:   "import <file>",
	Short: "Import configuration from JSON",
	Long: `Import SkillsManager configuration from a JSON file.
Supports merge (default) or replace mode.
Use --replace to clear existing data before importing, or --merge (default) to add alongside existing entries.

Registry skills are rebuilt from their recorded source (git or local path) before anything
is deleted: if a skill entry has no reconstructible source, the whole import fails without
touching the current configuration.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		filePath := args[0]

		if importReplace && cmd.Flags().Changed("merge") {
			return fmt.Errorf("--replace and --merge are mutually exclusive")
		}
		if importReplace {
			importMerge = false
		}

		// 读取文件
		var reader io.Reader
		if filePath == "-" {
			reader = os.Stdin
		} else {
			file, err := os.Open(filePath)
			if err != nil {
				return fmt.Errorf("opening file: %w", err)
			}
			defer file.Close()
			reader = file
		}

		data, err := io.ReadAll(reader)
		if err != nil {
			return fmt.Errorf("reading file: %w", err)
		}

		var exportData ExportData
		if err := json.Unmarshal(data, &exportData); err != nil {
			return fmt.Errorf("parsing JSON: %w", err)
		}

		if importDryRun {
			return printImportPreview(&exportData)
		}

		return performImport(&exportData)
	},
}

// dry-run 模式：打印将要导入的内容而不实际写入。没有来源的条目会被标注，
// 因为正式导入会拒绝它们（dry-run 本身只读，退出码保持成功）。

func printImportPreview(data *ExportData) error {
	fmt.Println("Import Preview")
	fmt.Println("==============")

	unreconstructible := 0
	missingSource := 0
	if len(data.Skills) > 0 {
		fmt.Printf("\nSkills:\n")
		for _, category := range sortedCategories(data.Skills) {
			for _, s := range data.Skills[category] {
				marker := ""
				if strings.TrimSpace(s.SourceURL) == "" {
					marker = "  ⚠ no source (import will refuse)"
					unreconstructible++
				}
				fmt.Printf("  - %s/%s%s\n", category, s.Name, marker)
			}
		}
	}

	if len(data.MCP) > 0 {
		fmt.Printf("\nMCP Servers:\n")
		for _, m := range data.MCP {
			marker := ""
			if strings.TrimSpace(m.SourceURL) == "" {
				if importReplace {
					marker = "  ⚠ no source (--replace will refuse)"
				} else {
					marker = "  ⚠ no source (will be skipped)"
				}
				missingSource++
			}
			fmt.Printf("  - %s%s\n", m.Name, marker)
		}
	}

	if len(data.Profiles) > 0 {
		fmt.Printf("\nProfiles:\n")
		for name := range data.Profiles {
			fmt.Printf("  - %s\n", name)
		}
	}

	if len(data.Prompts) > 0 {
		fmt.Printf("\nPrompt Sets:\n")
		for name := range data.Prompts {
			fmt.Printf("  - %s\n", name)
		}
	}

	if len(data.Projects) > 0 {
		fmt.Printf("\nProjects:\n")
		for _, p := range data.Projects {
			fmt.Printf("  - %s (profile: %s)\n", p.Path, p.Profile)
		}
	}

	if unreconstructible > 0 {
		fmt.Fprintf(os.Stderr, "warning: %d skill entr(ies) have no source metadata; a real import would fail without changing anything.\n", unreconstructible)
	}
	if missingSource > 0 {
		if importReplace {
			fmt.Fprintf(os.Stderr, "warning: %d MCP entr(ies) have no source metadata; --replace would refuse them without changing anything.\n", missingSource)
		} else {
			fmt.Fprintf(os.Stderr, "warning: %d MCP entr(ies) have no source metadata and will be skipped.\n", missingSource)
		}
	}

	fmt.Println("\nRun without --dry-run to apply changes.")
	return nil
}

// performImport 分两阶段执行：先为 skills 解析并校验来源（只读，可能克隆到
// source cache），全部通过后才开始删除/写入。这样 --replace 不会在校验失败前
// 清空已有数据。
func performImport(data *ExportData) error {
	// MCP 没有 provenance：--replace 会先清空已有 MCP，缺来源的条目再被跳过
	// 就等于静默丢数据。所以在任何删除/写入之前整批拒绝（技能与 MCP 均不变）。
	if importReplace {
		if err := validateReplaceMCPs(data); err != nil {
			return err
		}
	}
	skills, err := prepareSkillImports(data)
	if err != nil {
		return err
	}
	steps := []func() error{
		func() error { return applySkillImports(skills, importReplace) },
		func() error { return importMCP(data, importReplace) },
		func() error { return importProfiles(data, importReplace) },
		func() error { return importPrompts(data, importReplace) },
		func() error { return importProjects(data, importReplace) },
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}

	fmt.Println("✓ Import completed successfully")
	return nil
}

// validateReplaceMCPs 在 --replace 清空 MCP 之前校验条目来源：MCP 不记录
// provenance，清空后缺来源的条目无法重建，只能被跳过。
func validateReplaceMCPs(data *ExportData) error {
	missing := make([]string, 0, len(data.MCP))
	for _, m := range data.MCP {
		if strings.TrimSpace(m.SourceURL) == "" {
			missing = append(missing, mcpLabel(m))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("cannot replace MCP configurations from this export: %d entr(ies) have no source_url (%s); "+
		"re-add them with `sm add --mcp <definition.json>`, or use --merge, which keeps existing MCPs and skips them. Nothing was changed",
		len(missing), strings.Join(missing, ", "))
}

// warnOrFail 处理单项导入失败：strict（非 --merge）模式返回错误终止导入，
// merge 模式打印警告后继续。verb 为错误描述动词（adding/saving 等），
// kind 为类目名（skill/MCP/profile 等），label 为该项的标识。
func warnOrFail(verb, kind, label string, err error) error {
	if !importMerge {
		return fmt.Errorf("%s %s %s: %w", verb, kind, label, err)
	}
	fmt.Fprintf(os.Stderr, "warning: skipping %s %s: %v\n", kind, label, err)
	return nil
}

// skillImport 是一条已解析、尚未写入的技能导入项。
// dir 是已经就位的技能目录（source cache 或本地来源），tempDir 非空表示
// 该目录是导入过程创建的临时目录，写入后需要清理。
type skillImport struct {
	name     string
	category string
	dir      string
	origin   registry.SkillOrigin
	tempDir  string
}

// prepareSkillImports 把导出条目解析成可写入计划；任何一条无法安全重建都
// 返回错误，调用方此时还没有改动注册表。
func prepareSkillImports(data *ExportData) ([]skillImport, error) {
	if len(data.Skills) == 0 {
		return nil, nil
	}
	reg := registry.New(RegistryDir)
	var plans []skillImport
	var problems []string
	for _, category := range sortedCategories(data.Skills) {
		// category 非法时 Register 会失败，而 --replace 已经清空了 registry；
		// 因此必须在准备阶段（任何删除之前）校验。
		if err := validateImportCategory(category); err != nil {
			problems = append(problems, fmt.Sprintf("category %q: %v", category, err))
			continue
		}
		items := append([]registry.ItemDetail(nil), data.Skills[category]...)
		sort.SliceStable(items, func(i, j int) bool { return items[i].Name < items[j].Name })
		for _, s := range items {
			plan, err := resolveSkillImport(reg, category, s)
			if errors.Is(err, errImportSkip) {
				continue
			}
			if err != nil {
				problems = append(problems, fmt.Sprintf("skill %s: %v", importSkillLabel(category, s.Name), err))
				continue
			}
			plans = append(plans, plan)
		}
	}
	if len(problems) > 0 {
		// 准备阶段失败：已经就位的临时目录必须清理，否则每次失败都泄漏一份。
		for _, plan := range plans {
			if plan.tempDir != "" {
				os.RemoveAll(plan.tempDir)
			}
		}
		return nil, fmt.Errorf("cannot reconstruct %d skill entr(ies) from export; nothing was changed:\n  - %s",
			len(problems), strings.Join(problems, "\n  - "))
	}
	return plans, nil
}

// validateImportCategory 校验导出条目里的 category：空值由 Register 归一到
// global，其余必须是单个合法目录名（不含路径分隔或 ..）。
func validateImportCategory(category string) error {
	if category == "" {
		return nil
	}
	return registry.ValidateCategory(category)
}

// resolveSkillImport 把单条导出技能解析为（已就位目录 + 可刷新 origin）。
func resolveSkillImport(reg *registry.Registry, category string, s registry.ItemDetail) (skillImport, error) {
	origin, ok := originFromExport(s)
	if !ok {
		// merge 模式下目标已有同名原件：跳过不会丢数据。
		if !importReplace && s.Name != "" {
			if matches, err := reg.FindSkillCategories(s.Name); err == nil && len(matches) > 0 {
				fmt.Fprintf(os.Stderr, "warning: skill %s has no source metadata; already present in this registry, skipped\n", importSkillLabel(category, s.Name))
				return skillImport{}, errImportSkip
			}
		}
		hint := s.Name
		if hint == "" {
			hint = "<name>"
		}
		return skillImport{}, fmt.Errorf("export has no source_url/provenance (registry copy carries no source); "+
			"re-add it with `sm add <source>`, or move the files offline with "+
			"`sm sync export <bundle> --skill %s --apply` then `sm sync import <bundle> --apply`", hint)
	}

	dir, resolved, tempDir, err := materializeExportSource(origin, s.Name)
	if err != nil {
		return skillImport{}, err
	}
	return skillImport{name: s.Name, category: category, dir: dir, origin: resolved, tempDir: tempDir}, nil
}

// originFromExport 把导出条目还原成 origin。旧导出文件没有 source_kind：
// 按地址形态推断（git URL → git，本地路径 → local-snapshot）。
func originFromExport(s registry.ItemDetail) (registry.SkillOrigin, bool) {
	source := strings.TrimSpace(s.SourceURL)
	if source == "" {
		return registry.SkillOrigin{}, false
	}
	kind := registry.SourceKind(strings.TrimSpace(s.SourceKind))
	switch kind {
	case registry.SourceGit, registry.SourceLocalSnapshot, registry.SourceWellKnown:
	default:
		if registry.IsGitURL(source) {
			kind = registry.SourceGit
		} else {
			kind = registry.SourceLocalSnapshot
		}
	}
	return registry.SkillOrigin{
		SchemaVersion: registry.MetadataSchemaVersion,
		SourceKind:    kind,
		Source:        source,
		Ref:           strings.TrimSpace(s.Ref),
		RefKind:       registry.RefKind(strings.TrimSpace(s.RefKind)),
		SubPath:       strings.TrimSpace(s.SubPath),
		Commit:        strings.TrimSpace(s.Commit),
	}, true
}

// materializeExportSource 让来源在本地就位（必要时克隆到 source cache 或
// 物化单个 SKILL.md），返回技能目录、应写入的 origin 与临时目录。
func materializeExportSource(origin registry.SkillOrigin, wantName string) (dir string, resolved registry.SkillOrigin, tempDir string, err error) {
	switch origin.SourceKind {
	case registry.SourceGit:
		dir, resolved, err = materializeGitSource(origin, wantName)
		return dir, resolved, "", err
	case registry.SourceLocalSnapshot:
		return materializeLocalSource(origin, wantName)
	case registry.SourceWellKnown:
		return "", origin, "", fmt.Errorf("well-known source %q cannot be rebuilt from an export; re-install it with `sm install %s`", origin.Source, origin.Source)
	}
	return "", origin, "", fmt.Errorf("unsupported source kind %q", origin.SourceKind)
}

// materializeGitSource 通过 source cache 就位 git 来源并定位技能子目录。
func materializeGitSource(origin registry.SkillOrigin, wantName string) (string, registry.SkillOrigin, error) {
	sub, err := cleanSubPath(origin.SubPath)
	if err != nil {
		return "", origin, err
	}
	acquired, err := sourcecache.New(DataDir).Acquire(origin.Source, origin.Ref, false)
	if err != nil {
		return "", origin, fmt.Errorf("fetching %q: %w", origin.Source, err)
	}
	dir, resolvedSub, err := locateSkillDir(acquired.Path, sub, wantName)
	if err != nil {
		return "", origin, err
	}

	// ref kind：导出值缺失/未知时用克隆结果解析（分支/tag/commit 语义可继续跟踪）。
	ref, refKind := origin.Ref, origin.RefKind
	if refKind == registry.RefUnknown {
		ref, refKind, err = registry.ResolveRefKind(origin.Ref, acquired.Path)
		if err != nil {
			return "", origin, fmt.Errorf("resolving ref %q: %w", origin.Ref, err)
		}
	}
	commit := origin.Commit
	if commit == "" {
		commit = acquired.Metadata.Commit
	}
	return dir, registry.SkillOrigin{
		SchemaVersion: registry.MetadataSchemaVersion,
		SourceKind:    registry.SourceGit,
		Source:        origin.Source,
		Ref:           ref,
		RefKind:       refKind,
		SubPath:       resolvedSub,
		Commit:        commit,
	}, nil
}

// materializeLocalSource 就位本地来源（目录或单个 SKILL.md 文件）。
// 路径不存在时明确报错：这类条目只能靠离线搬运（sm sync）恢复技能文件本身。
func materializeLocalSource(origin registry.SkillOrigin, wantName string) (string, registry.SkillOrigin, string, error) {
	source := origin.Source
	info, err := os.Stat(source)
	if err != nil {
		hint := wantName
		if hint == "" {
			hint = "<name>"
		}
		return "", origin, "", fmt.Errorf("source path %q is not available on this machine; move the files offline with "+
			"`sm sync export <bundle> --skill %s --apply` then `sm sync import <bundle> --apply`", source, hint)
	}
	sub, err := cleanSubPath(origin.SubPath)
	if err != nil {
		return "", origin, "", err
	}

	if !info.IsDir() {
		if filepath.Base(source) != "SKILL.md" {
			return "", origin, "", fmt.Errorf("local source %q is neither a directory nor SKILL.md", source)
		}
		if sub != "" && sub != "." {
			return "", origin, "", fmt.Errorf("sub_path %q does not apply to a single-file source", sub)
		}
		staged, tempDir, err := stageSingleSkillFile(source)
		if err != nil {
			return "", origin, "", err
		}
		if err := matchCandidateName(staged, wantName); err != nil {
			os.RemoveAll(tempDir)
			return "", origin, "", err
		}
		return staged, localSnapshotOrigin(origin, "."), tempDir, nil
	}

	dir, resolvedSub, err := locateSkillDir(source, sub, wantName)
	if err != nil {
		return "", origin, "", err
	}
	return dir, localSnapshotOrigin(origin, resolvedSub), "", nil
}

// localSnapshotOrigin 构造本地快照 origin（不含 ref/commit 语义）。
func localSnapshotOrigin(origin registry.SkillOrigin, sub string) registry.SkillOrigin {
	return registry.SkillOrigin{
		SchemaVersion: registry.MetadataSchemaVersion,
		SourceKind:    registry.SourceLocalSnapshot,
		Source:        origin.Source,
		SubPath:       sub,
	}
}

// locateSkillDir 在 root 内定位要导入的唯一技能目录，并校验其 frontmatter name
// 与导出记录一致：既防止把整个仓库当作技能导入，也防止导入同名之外的东西。
func locateSkillDir(root, sub, wantName string) (string, string, error) {
	if sub != "" && sub != "." {
		dir := filepath.Join(root, filepath.FromSlash(sub))
		if !withinDir(root, dir) {
			return "", "", fmt.Errorf("sub_path %q escapes the source root", sub)
		}
		if _, err := os.Stat(dir); err != nil {
			return "", "", fmt.Errorf("sub_path %q not found in source: %w", sub, err)
		}
		if err := matchCandidateName(dir, wantName); err != nil {
			return "", "", err
		}
		return dir, sub, nil
	}

	// 未指定 sub_path（旧导出 / .git 兜底）：根 SKILL.md 优先，其次按名称发现。
	if _, err := os.Stat(filepath.Join(root, "SKILL.md")); err == nil {
		if err := matchCandidateName(root, wantName); err == nil {
			return root, ".", nil
		}
	}
	discovered, err := registry.DiscoverSkillsWithOptions(root, registry.DiscoverOptions{AutoFullDepth: true})
	if err != nil {
		return "", "", fmt.Errorf("discovering skills in source: %w", err)
	}
	var matches []registry.DiscoveredSkill
	for _, d := range discovered {
		if wantName == "" || d.Name == wantName {
			matches = append(matches, d)
		}
	}
	switch len(matches) {
	case 1:
		rel, err := filepath.Rel(root, matches[0].Path)
		if err != nil {
			return "", "", err
		}
		if err := matchCandidateName(matches[0].Path, wantName); err != nil {
			return "", "", err
		}
		return matches[0].Path, filepath.ToSlash(rel), nil
	case 0:
		return "", "", fmt.Errorf("skill %q not found in source; refusing to import the whole source", wantName)
	default:
		return "", "", fmt.Errorf("skill %q is ambiguous in source (%d matches); refusing to guess", wantName, len(matches))
	}
}

// matchCandidateName 校验目录里的 SKILL.md 就是导出记录的那个技能。
func matchCandidateName(dir, wantName string) error {
	if wantName == "" {
		return nil
	}
	name, _, err := registry.ValidateCandidate(dir)
	if err != nil {
		return fmt.Errorf("invalid skill at %s: %w", dir, err)
	}
	if name != wantName {
		return fmt.Errorf("source contains skill %q, not the exported %q; refusing to import a different skill", name, wantName)
	}
	return nil
}

// stageSingleSkillFile 把单个 SKILL.md 物化到临时目录，以便复用目录校验。
func stageSingleSkillFile(source string) (dir string, tempDir string, err error) {
	tmp, err := os.MkdirTemp("", "sm-import-skill-*")
	if err != nil {
		return "", "", fmt.Errorf("creating temp dir: %w", err)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		os.RemoveAll(tmp)
		return "", "", fmt.Errorf("reading %s: %w", source, err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "SKILL.md"), data, 0644); err != nil {
		os.RemoveAll(tmp)
		return "", "", fmt.Errorf("staging %s: %w", source, err)
	}
	return tmp, tmp, nil
}

// applySkillImports 写入已校验的技能计划：replace 时先清空，再逐个 Register。
func applySkillImports(plans []skillImport, replace bool) error {
	if len(plans) == 0 {
		return nil
	}
	reg := registry.New(RegistryDir)

	if replace {
		existing, _ := reg.ListSkillDetails()
		for category, skills := range existing {
			for _, s := range skills {
				if err := reg.RemoveSkill(s.Name, category, ""); err != nil {
					fmt.Fprintf(os.Stderr, "warning: removing skill %s/%s: %v\n", category, s.Name, err)
				}
			}
		}
	}

	for _, plan := range plans {
		if plan.tempDir != "" {
			defer os.RemoveAll(plan.tempDir)
		}
		if _, err := reg.Register(plan.dir, plan.category, plan.origin, false); err != nil {
			if ferr := warnOrFail("adding", "skill", importSkillLabel(plan.category, plan.name), err); ferr != nil {
				return ferr
			}
		}
	}
	return nil
}

// importMCP 导入 MCP 类目：replace 时先移除已有 MCP。
//
// file 形态的 MCP 不记录来源，导出后无法重建；这类条目跳过但必须显式告警，
// 不能像以前那样静默成功（skills 类目则整批拒绝，见 prepareSkillImports）。
func importMCP(data *ExportData, replace bool) error {
	if len(data.MCP) == 0 {
		return nil
	}
	reg := registry.New(RegistryDir)

	missing := make([]string, 0, len(data.MCP))
	for _, m := range data.MCP {
		if strings.TrimSpace(m.SourceURL) == "" {
			missing = append(missing, mcpLabel(m))
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(os.Stderr, "warning: skipping %d MCP entr(ies) with no source_url (%s); re-add them with `sm add --mcp <definition.json>`\n",
			len(missing), strings.Join(missing, ", "))
	}

	if replace {
		existing, _ := reg.ListMCPDetails()
		for _, m := range existing {
			if err := reg.RemoveMCP(m.Name); err != nil {
				fmt.Fprintf(os.Stderr, "warning: removing MCP %s: %v\n", m.Name, err)
			}
		}
	}

	for _, m := range data.MCP {
		if strings.TrimSpace(m.SourceURL) == "" {
			continue // 已在上面显式告警
		}
		if err := reg.AddMCP(m.SourceURL); err != nil {
			if ferr := warnOrFail("adding", "MCP", m.Name, err); ferr != nil {
				return ferr
			}
		}
	}
	return nil
}

// importProfiles 导入 profiles 类目：replace 时先删除已有 profiles。
func importProfiles(data *ExportData, replace bool) error {
	if len(data.Profiles) == 0 {
		return nil
	}
	loader := profile.NewLoader(ProfilesDir)

	if replace {
		existing, _ := loader.List()
		for _, name := range existing {
			if err := loader.Delete(name); err != nil {
				fmt.Fprintf(os.Stderr, "warning: removing profile %s: %v\n", name, err)
			}
		}
	}

	for name, config := range data.Profiles {
		if err := loader.Save(name, config); err != nil {
			if ferr := warnOrFail("saving", "profile", name, err); ferr != nil {
				return ferr
			}
		}
	}
	return nil
}

// importPrompts 导入 prompt sets 类目：replace 时先删除已有 prompt sets。
func importPrompts(data *ExportData, replace bool) error {
	if len(data.Prompts) == 0 {
		return nil
	}
	manager := prompt.NewManager(filepath.Join(RegistryDir, "prompts"))

	if replace {
		existing, _ := manager.List()
		for _, name := range existing {
			if err := manager.Delete(name); err != nil {
				fmt.Fprintf(os.Stderr, "warning: removing prompt set %s: %v\n", name, err)
			}
		}
	}

	for name, ps := range data.Prompts {
		if ps == nil {
			continue
		}
		if ps.Name == "" {
			ps.Name = name
		}
		if err := manager.Save(ps); err != nil {
			if ferr := warnOrFail("saving", "prompt set", name, err); ferr != nil {
				return ferr
			}
		}
	}
	return nil
}

// importProjects 导入 projects 类目：replace 时先移除已有 projects。
func importProjects(data *ExportData, replace bool) error {
	if len(data.Projects) == 0 {
		return nil
	}
	database, err := openDB()
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()

	if replace {
		existing, _ := database.GetAllProjects()
		for _, p := range existing {
			if err := database.RemoveProject(p.Path); err != nil {
				fmt.Fprintf(os.Stderr, "warning: removing project %s: %v\n", p.Path, err)
			}
		}
	}

	for _, p := range data.Projects {
		if err := database.UpsertProject(p.Path, p.Profile, p.ExtraSkills, p.ExtraMCP); err != nil {
			if ferr := warnOrFail("importing", "project", p.Path, err); ferr != nil {
				return ferr
			}
		}
	}
	return nil
}

// ── 小工具 ──

// sortedCategories 返回稳定的 category 顺序（map 迭代无序，错误信息需可复现）。
func sortedCategories(skills map[string][]registry.ItemDetail) []string {
	categories := make([]string, 0, len(skills))
	for category := range skills {
		categories = append(categories, category)
	}
	sort.Strings(categories)
	return categories
}

func importSkillLabel(category, name string) string {
	if name == "" {
		return category + "/<unnamed>"
	}
	return category + "/" + name
}

func mcpLabel(m registry.ItemDetail) string {
	if m.Name == "" {
		return m.Path
	}
	return m.Name
}

// cleanSubPath 校验来源内相对路径：禁止绝对路径与 ".."，防止越出根目录。
func cleanSubPath(sub string) (string, error) {
	if sub == "" {
		return "", nil
	}
	if filepath.IsAbs(sub) {
		return "", fmt.Errorf("sub_path %q must be relative", sub)
	}
	if registry.SanitizeSubpath(sub) == "" {
		return "", fmt.Errorf("unsafe sub_path %q", sub)
	}
	return sub, nil
}

// withinDir 报告 target 是否位于 root 之内（已清理路径）。
func withinDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func init() {
	importCmd.Flags().BoolVar(&importDryRun, "dry-run", false, "Show what would be imported without making changes")
	importCmd.Flags().BoolVar(&importMerge, "merge", true, "Merge with existing data (default)")
	importCmd.Flags().BoolVar(&importReplace, "replace", false, "Replace existing data (clear everything first)")

	rootCmd.AddCommand(importCmd)
}
