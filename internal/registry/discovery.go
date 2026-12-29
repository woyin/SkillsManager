// Package registry 的 discovery.go 负责在克隆的仓库（或本地目录）中
// 扫描出所有可识别的技能（SKILL.md）。
//
// 支持三种仓库布局：
//  1. 扁平布局： container/<name>/SKILL.md
//  2. 目录布局： container/<category>/<name>/SKILL.md
//  3. 插件清单： .{claude,codex,agents,gemini}-plugin/ 下的
//     marketplace.json 或 plugin.json
//
// 此外，若仓库根直接存在 SKILL.md，则整个目录被视为单个技能。
package registry

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/woyin/skills-manager/internal/lockfile"
)

// 标准技能发现路径（取自 vercel-labs/skills 约定 + npx skills 的
// AGENT_PROJECT_SKILL_DIRS）。遍历顺序即优先级：先匹配的容器先收录，
// 后续同名技能会被忽略。
var skillContainerDirs = []string{
	".",
	"skills",
	"skills/.curated",
	"skills/.experimental",
	"skills/.system",
	// Agent-specific project skill dirs (aligned with npx skills).
	".agents/skills",
	".claude/skills",
	".codex/skills",
	".gemini/skills",
	".cline/skills",
	".codebuddy/skills",
	".commandcode/skills",
	".continue/skills",
	".github/skills",
	".goose/skills",
	".grok/skills",
	".iflow/skills",
	".junie/skills",
	".kilocode/skills",
	".kimchi/skills",
	".kiro/skills",
	".mux/skills",
	".neovate/skills",
	".opencode/skills",
	".openhands/skills",
	".pi/skills",
	".qoder/skills",
	".roo/skills",
	".trae/skills",
	".windsurf/skills",
	".zcode/skills",
	".zencoder/skills",
}

// 插件清单可能所在的目录名（不同 AI 代理使用不同前缀）。
var pluginManifestDirs = []string{".claude-plugin", ".codex-plugin", ".agents-plugin", ".gemini-plugin"}

// isSkipDir 判断目录名是否应在技能发现时跳过：版本控制、依赖目录与各类
// 构建产物（对齐 npx skills 的 SKIP_DIRS：node_modules, .git, dist, build,
// __pycache__）。
func isSkipDir(name string) bool {
	switch name {
	case ".git", "node_modules", "dist", "build", "__pycache__":
		return true
	}
	return false
}

// DiscoverOptions 控制 DiscoverSkillsWithOptions 的发现行为。
type DiscoverOptions struct {
	// FullDepth 为 true 时，除标准容器扫描外，无条件递归遍历整个仓库，
	// 把容器目录之外（如 examples/、tests/ 下）任何含 SKILL.md 的目录
	// 也收录进来。对齐 npx skills 的 --full-depth。已发现的同名技能
	// 不被覆盖（shallower shadows deeper）。
	FullDepth bool

	// AutoFullDepth 为 true 时，若标准容器扫描 + 根 SKILL.md 兜底均未
	// 发现任何技能，则自动回退到一次全仓库递归（对齐 npx skills 的
	// "If no skills found in standard locations, a recursive search is
	// performed"）。与 FullDepth 的区别：仅在标准位置为空时才触发，
	// 因此对正常仓库（有标准技能）无额外开销。add/install 的发现路径
	// 默认启用它。
	AutoFullDepth bool

	// IncludeInternal 为 true 时，不过滤 metadata.internal 为真的技能。
	// 对齐 npx skills 的 includeInternal 选项：当用户通过 --skill 明确
	// 选择技能时（或相应工作流），内部技能应可见以便被选中。
	IncludeInternal bool
}

// DiscoverSkills 在 dir 下查找所有 SKILL.md，返回已发现的技能列表。
// 等价于 DiscoverSkillsWithOptions(dir, DiscoverOptions{})，供不需要
// full-depth 的调用方使用。
// 内部技能（metadata.internal: true）默认会被过滤掉，除非环境变量
// INSTALL_INTERNAL_SKILLS 被设为真值。
func DiscoverSkills(dir string) ([]DiscoveredSkill, error) {
	return DiscoverSkillsWithOptions(dir, DiscoverOptions{})
}

// DiscoverSkillsWithOptions 是发现的完整入口：先按标准容器布局扫描，
// 再按 opts.FullDepth 决定是否递归全仓库补收容器外的 SKILL.md。
func DiscoverSkillsWithOptions(dir string, opts DiscoverOptions) ([]DiscoveredSkill, error) {
	var skills []DiscoveredSkill
	lockedSkillNames := loadLockedProjectSkillNames(dir)

	// seen 用于按技能名去重；由于容器遍历有顺序，先发现者优先。
	seen := make(map[string]bool)

	// visitedDirs 记录已检查过的技能目录（filepath.Clean 后的路径）。
	// 容器列表存在重叠（例如 "." 已扫描 skills/<name>，随后 "skills"
	// 容器会再次命中同一目录），在解析 frontmatter 之前直接跳过。
	visitedDirs := make(map[string]bool)

	discoverInContainers(dir, lockedSkillNames, seen, visitedDirs, &skills)
	discoverFromPluginManifests(dir, lockedSkillNames, seen, visitedDirs, &skills)
	discoverRootSkill(dir, lockedSkillNames, seen, visitedDirs, &skills)
	discoverFullDepthIfNeeded(dir, opts, len(skills) > 0, lockedSkillNames, seen, visitedDirs, &skills)
	return filterInternal(skills, opts.IncludeInternal), nil
}

// dirEntriesResult 缓存一次 os.ReadDir 的结果（含失败），使重叠容器
// 复用同一目录项列表而不重复触发系统调用。
type dirEntriesResult struct {
	entries []os.DirEntry
	ok      bool
}

// discoverInContainers 按标准容器布局扫描：扁平布局 container/<name>/SKILL.md
// 与目录布局 container/<category>/<name>/SKILL.md。
func discoverInContainers(dir string, lockedSkillNames []string, seen map[string]bool, visitedDirs map[string]bool, skills *[]DiscoveredSkill) {
	// dirEntriesCache 按 Clean 后的路径缓存目录项，避免 "." 与 "skills"、
	// "skills" 与 "skills/.curated" 等容器重叠时对同一目录重复 os.ReadDir。
	dirEntriesCache := make(map[string]dirEntriesResult)
	readDir := func(path string) ([]os.DirEntry, bool) {
		key := filepath.Clean(path)
		if cached, found := dirEntriesCache[key]; found {
			return cached.entries, cached.ok
		}
		// os.ReadDir 对不存在的目录直接返回 ENOENT，省去一次额外的 Stat。
		entries, err := os.ReadDir(path)
		result := dirEntriesResult{entries: entries, ok: err == nil}
		if err != nil {
			result.entries = nil
		}
		dirEntriesCache[key] = result
		return result.entries, result.ok
	}

	for _, container := range skillContainerDirs {
		containerPath := filepath.Join(dir, container)
		entries, ok := readDir(containerPath)
		if !ok {
			continue
		}

		for _, entry := range entries {
			// 仅处理目录；跳过版本控制、依赖与构建产物目录。
			if !entry.IsDir() || isSkipDir(entry.Name()) {
				continue
			}

			skillDir := filepath.Join(containerPath, entry.Name())

			// 扁平布局：container/<name>/SKILL.md
			tryAddSkill(dir, skillDir, entry.Name(), "", lockedSkillNames, seen, visitedDirs, skills)

			// 目录布局：container/<category>/<name>/SKILL.md
			subEntries, ok := readDir(skillDir)
			if !ok {
				continue
			}
			for _, subEntry := range subEntries {
				if !subEntry.IsDir() {
					continue
				}
				subSkillDir := filepath.Join(skillDir, subEntry.Name())
				tryAddSkill(dir, subSkillDir, subEntry.Name(), "", lockedSkillNames, seen, visitedDirs, skills)
			}
		}
	}
}

// discoverFromPluginManifests 检查 .claude-plugin / .codex-plugin /
// .agents-plugin / .gemini-plugin 目录下的 marketplace.json（多插件）
// 与 plugin.json（单插件）。
func discoverFromPluginManifests(dir string, lockedSkillNames []string, seen map[string]bool, visitedDirs map[string]bool, skills *[]DiscoveredSkill) {
	for _, pluginDirName := range pluginManifestDirs {
		pluginDir := filepath.Join(dir, pluginDirName)
		discoverMarketplaceManifest(dir, pluginDir, lockedSkillNames, seen, visitedDirs, skills)
		discoverSinglePluginManifest(dir, pluginDir, lockedSkillNames, seen, visitedDirs, skills)
	}
}

// discoverMarketplaceManifest 解析 marketplace.json（一个清单可声明多个插件）。
func discoverMarketplaceManifest(dir, pluginDir string, lockedSkillNames []string, seen map[string]bool, visitedDirs map[string]bool, skills *[]DiscoveredSkill) {
	data, err := os.ReadFile(filepath.Join(pluginDir, "marketplace.json"))
	if err != nil {
		return
	}
	var marketplace pluginMarketplace
	if err := json.Unmarshal(data, &marketplace); err != nil {
		return
	}
	pluginRoot := resolvePluginRoot(dir, marketplace.Metadata.PluginRoot)
	addPluginSkills(dir, marketplace.Plugins, pluginRoot, lockedSkillNames, seen, visitedDirs, skills)
}

// discoverSinglePluginManifest 解析 plugin.json（单个插件定义）。
func discoverSinglePluginManifest(dir, pluginDir string, lockedSkillNames []string, seen map[string]bool, visitedDirs map[string]bool, skills *[]DiscoveredSkill) {
	data, err := os.ReadFile(filepath.Join(pluginDir, "plugin.json"))
	if err != nil {
		return
	}
	var plugin pluginManifest
	if err := json.Unmarshal(data, &plugin); err != nil {
		return
	}
	pluginRoot := resolvePluginRoot(dir, plugin.PluginRoot)
	addPluginSkills(dir, []pluginManifest{plugin}, pluginRoot, lockedSkillNames, seen, visitedDirs, skills)
}

// discoverRootSkill 若以上标准位置都未发现技能，则把仓库根目录下的
// SKILL.md 视为整个仓库即一个技能。
func discoverRootSkill(dir string, lockedSkillNames []string, seen map[string]bool, visitedDirs map[string]bool, skills *[]DiscoveredSkill) {
	rootMD := filepath.Join(dir, "SKILL.md")
	if seen["."] {
		return
	}
	cleanDir := filepath.Clean(dir)
	if visitedDirs[cleanDir] {
		return
	}
	visitedDirs[cleanDir] = true
	fm, ok := parseSkillFrontmatterIfExists(rootMD)
	if !ok {
		return
	}
	name := usableSkillName(fm.Name, filepath.Base(dir))
	if seen[name] {
		return
	}
	seen["."] = true
	seen[name] = true
	*skills = append(*skills, DiscoveredSkill{
		Name:        SanitizeMetadata(name),
		Description: SanitizeMetadata(fm.Description),
		Path:        dir,
		SkillMDPath: rootMD,
		Internal:    fm.Internal,
	})
}

// discoverFullDepthIfNeeded 决定是否执行全仓库递归补收：
//   - FullDepth：无条件递归，把容器目录外任何含 SKILL.md 的目录也收录
//     （--full-depth；已发现的同名技能优先，shallower shadows deeper）；
//   - AutoFullDepth：标准位置一无所获时回退递归，避免漏掉完全放在
//     非标准布局（如 examples/<x>/<y>/SKILL.md）里的技能。
func discoverFullDepthIfNeeded(dir string, opts DiscoverOptions, foundAny bool, lockedSkillNames []string, seen map[string]bool, visitedDirs map[string]bool, skills *[]DiscoveredSkill) {
	if opts.FullDepth {
		discoverFullDepth(dir, lockedSkillNames, seen, visitedDirs, skills)
		return
	}
	if opts.AutoFullDepth && !foundAny {
		discoverFullDepth(dir, lockedSkillNames, seen, visitedDirs, skills)
	}
}

// filterInternal 过滤内部技能（metadata.internal: true），除非显式包含
// 或环境变量 INSTALL_INTERNAL_SKILLS 为真值。
func filterInternal(skills []DiscoveredSkill, include bool) []DiscoveredSkill {
	if include || internalSkillsVisible() {
		return skills
	}
	filtered := skills[:0]
	for _, s := range skills {
		if !s.Internal {
			filtered = append(filtered, s)
		}
	}
	return filtered
}

// discoverFullDepth 从 root 递归遍历整个目录树，把每个含 SKILL.md 的目录
// 经 tryAddSkill 尝试收录。跳过 .git / node_modules 这类噪音目录。
// 不重复收录标准容器已发现的同名技能（tryAddSkill 内部按 seen 去重）。
func discoverFullDepth(root string, lockedSkillNames []string, seen map[string]bool, visitedDirs map[string]bool, skills *[]DiscoveredSkill) {
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // 某个子树不可读就跳过，继续遍历其它
		}
		if d.IsDir() {
			// 跳过版本控制、依赖与构建产物目录，避免无意义遍历与误收录。
			if isSkipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		// 命中 SKILL.md：以其父目录作为技能目录尝试收录。
		if d.Name() == "SKILL.md" {
			skillDir := filepath.Dir(path)
			tryAddSkill(root, skillDir, filepath.Base(skillDir), "", lockedSkillNames, seen, visitedDirs, skills)
		}
		return nil
	})
}

// tryAddSkill 尝试把 skillDir 作为技能目录加入列表。
// 若该目录无 SKILL.md，或者同名技能已收录，则什么都不做。
//
// 采用 os.Stat 做存在性预检，绝大多数候选目录没有 SKILL.md，
// 廉价的 Stat 让我们避免昂贵的 ReadFile 打开/关闭开销。
func tryAddSkill(sourceRoot, skillDir, name, pluginName string, lockedSkillNames []string, seen map[string]bool, visitedDirs map[string]bool, skills *[]DiscoveredSkill) {
	// 在读取/解析 SKILL.md 之前按 Clean 路径去重，重叠容器命中同一
	// 技能目录时不再重复 open + frontmatter 解析。
	cleanSkillDir := filepath.Clean(skillDir)
	if visitedDirs[cleanSkillDir] {
		return
	}
	visitedDirs[cleanSkillDir] = true

	skillMD := filepath.Join(skillDir, "SKILL.md")
	fm, ok := parseSkillFrontmatterIfExists(skillMD)
	if !ok {
		return
	}
	name = usableSkillName(fm.Name, name)
	if isInstalledProjectSkill(sourceRoot, skillDir, name, lockedSkillNames) {
		return
	}
	if seen[name] {
		return
	}
	seen[name] = true
	*skills = append(*skills, DiscoveredSkill{
		Name:        SanitizeMetadata(name),
		Description: SanitizeMetadata(fm.Description),
		Path:        skillDir,
		SkillMDPath: skillMD,
		PluginName:  pluginName,
		Internal:    fm.Internal,
	})
}

// parseSkillFrontmatterIfExists 在单次 open 内完成存在性检查与 frontmatter
// 解析，避免先 os.Stat 再 open 的重复系统调用。第二个返回值表示文件是否
// 可打开；文件存在但读取失败时仍返回零值（与原 Stat+parse 行为一致）。
func parseSkillFrontmatterIfExists(skillMDPath string) (skillFrontmatter, bool) {
	f, err := os.Open(skillMDPath)
	if err != nil {
		return skillFrontmatter{}, false
	}
	bufPtr := frontmatterBufPool.Get().(*[]byte)
	defer frontmatterBufPool.Put(bufPtr)
	buf := *bufPtr

	n, readErr := io.ReadFull(f, buf)
	complete := readErr == io.EOF || readErr == io.ErrUnexpectedEOF
	if readErr != nil && !complete {
		_ = f.Close()
		return skillFrontmatter{}, true
	}
	if complete {
		_ = f.Close()
		return parseFrontmatterBytes(buf[:n]), true
	}

	prefix := buf[:n]
	if bytes.HasPrefix(prefix, []byte("---")) {
		if bytes.Contains(prefix[3:], []byte("\n---")) {
			_ = f.Close()
			return parseFrontmatterBytes(prefix), true
		}
	}

	_ = f.Close()
	data, err := os.ReadFile(skillMDPath)
	if err != nil {
		return skillFrontmatter{}, true
	}
	return parseFrontmatterBytes(data), true
}

// loadLockedProjectSkillNames reads the source repository's local lockfile.
// A missing or malformed lock is treated as empty, matching npx skills' safe
// discovery behavior: a source lock must never prevent discovery entirely.
func loadLockedProjectSkillNames(dir string) []string {
	lock, err := lockfile.NewManager(dir).Load()
	if err != nil {
		return nil
	}
	return lock.SortedNames()
}

// isInstalledProjectSkill reports whether a discovered source skill has
// already been recorded in that source repository's lockfile. Only skills
// located under an agent project skill directory are filtered; ordinary
// skills/ entries remain installable even when their names occur in the lock.
func isInstalledProjectSkill(sourceRoot, skillDir, skillName string, lockedSkillNames []string) bool {
	if len(lockedSkillNames) == 0 {
		return false
	}
	relativeDir, err := filepath.Rel(sourceRoot, skillDir)
	if err != nil || !isAgentProjectSkillPath(relativeDir) {
		return false
	}
	return matchesLockedSkillName(skillName, lockedSkillNames) ||
		matchesLockedSkillName(filepath.Base(skillDir), lockedSkillNames)
}

// isAgentProjectSkillPath reuses skillContainerDirs as the source of truth
// while excluding the general repository skill containers at its beginning.
func isAgentProjectSkillPath(relativeDir string) bool {
	relativeDir = filepath.ToSlash(relativeDir)
	for _, containerDir := range skillContainerDirs {
		if !strings.HasPrefix(containerDir, ".") || !strings.HasSuffix(containerDir, "/skills") {
			continue
		}
		if relativeDir == containerDir || strings.HasPrefix(relativeDir, containerDir+"/") {
			return true
		}
	}
	return false
}

func matchesLockedSkillName(candidate string, lockedSkillNames []string) bool {
	for _, lockedName := range lockedSkillNames {
		if strings.EqualFold(candidate, lockedName) {
			return true
		}
	}
	return false
}

// resolvePluginRoot 把清单声明的 pluginRoot（可能是相对路径）解析为
// 绝对路径；为空时回退为仓库根 dir。
func resolvePluginRoot(dir, pluginRoot string) string {
	if pluginRoot == "" {
		return dir
	}
	if filepath.IsAbs(pluginRoot) {
		return pluginRoot
	}
	return filepath.Join(dir, pluginRoot)
}

// addPluginSkills 遍历清单声明的若干插件，把其中每个技能相对路径解析为
// 绝对路径，存在 SKILL.md 即收录。
func addPluginSkills(sourceRoot string, plugins []pluginManifest, pluginRoot string, lockedSkillNames []string, seen map[string]bool, visitedDirs map[string]bool, skills *[]DiscoveredSkill) {
	for _, plugin := range plugins {
		for _, relPath := range plugin.Skills {
			skillPath := relPath
			if !filepath.IsAbs(skillPath) {
				skillPath = filepath.Join(pluginRoot, relPath)
			}
			tryAddSkill(sourceRoot, skillPath, filepath.Base(skillPath), plugin.Name, lockedSkillNames, seen, visitedDirs, skills)
			// 标准容器扫描可能已先发现同一技能（pluginName 为空）。
			// 按解析后的绝对路径回填 pluginName，对齐 npx 的 enhanceSkill 行为。
			backfillPluginName(skillPath, plugin.Name, *skills)
		}
	}
}

// backfillPluginName 把已发现技能（按解析路径匹配）的 PluginName 设为 pluginName。
// 仅当现有 PluginName 为空时才覆盖，避免优先级更高的来源被改写。
func backfillPluginName(skillPath, pluginName string, skills []DiscoveredSkill) {
	abs, err := filepath.Abs(skillPath)
	if err != nil {
		abs = skillPath
	}
	for i := range skills {
		if skills[i].PluginName != "" {
			continue
		}
		existing, err := filepath.Abs(skills[i].Path)
		if err != nil {
			existing = skills[i].Path
		}
		if existing == abs {
			skills[i].PluginName = pluginName
		}
	}
}
