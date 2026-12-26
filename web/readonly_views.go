// Package web 的 readonly_views.go 提供只读扩展视角：
//   - GET /api/profiles  列举全部 Profile 及其成员在 Registry 中的有效性；
//   - GET /api/skill     返回单个已注册技能的评分明细、Lint 发现、Origin 元数据与 SKILL.md 内容；
//   - GET /api/plan      对已登记项目或当前启动工作区生成只读 Curation Plan 预览。
//
// 所有接口仅做只读查询，绝不写盘、绝不读取未登记的任意路径。
//
// Input: errors, fmt, net/http, os, path/filepath, sort, github.com/woyin/skills-manager/internal/curation, github.com/woyin/skills-manager/internal/profile, github.com/woyin/skills-manager/internal/registry, github.com/woyin/skills-manager/internal/tool
// Output: func (*Handler).handleProfiles, func (*Handler).handleSkill, func (*Handler).handlePlan
// Pos: API层-Web只读扩展视图处理器
package web

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/woyin/skills-manager/internal/curation"
	"github.com/woyin/skills-manager/internal/profile"
	"github.com/woyin/skills-manager/internal/registry"
	"github.com/woyin/skills-manager/internal/tool"
)

const maxSkillContentBytes = 256 * 1024

type profileItem struct {
	Name   string   `json:"name"`
	Skills []string `json:"skills"`
	MCP    []string `json:"mcp"`
	Valid  bool     `json:"valid"`
	Issues []string `json:"issues"`
}

type lintFindingItem struct {
	Level   string `json:"level"`
	Message string `json:"message"`
}

type skillLintDetail struct {
	HasErrors bool              `json:"has_errors"`
	Errors    int               `json:"errors"`
	Warnings  int               `json:"warnings"`
	Findings  []lintFindingItem `json:"findings"`
}

type skillOriginDetail struct {
	HasFile     bool   `json:"has_file"`
	Valid       bool   `json:"valid"`
	UpdateClass string `json:"update_class"`
	SourceKind  string `json:"source_kind,omitempty"`
	Source      string `json:"source,omitempty"`
	Ref         string `json:"ref,omitempty"`
	RefKind     string `json:"ref_kind,omitempty"`
	SubPath     string `json:"sub_path,omitempty"`
	Commit      string `json:"commit,omitempty"`
}

type skillDetailResponse struct {
	Name             string               `json:"name"`
	Category         string               `json:"category"`
	Path             string               `json:"path"`
	SourceURL        string               `json:"source_url,omitempty"`
	LastUpdated      string               `json:"last_updated"`
	Origin           skillOriginDetail    `json:"origin"`
	Score            *registry.SkillScore `json:"score"`
	Lint             skillLintDetail      `json:"lint"`
	Content          string               `json:"content"`
	ContentTruncated bool                 `json:"content_truncated,omitempty"`
}

type planResponse struct {
	Project             string              `json:"project"`
	Baseline            *curation.Baseline  `json:"baseline"`
	Bootstrap           bool                `json:"bootstrap"`
	Proposals           []curation.Proposal `json:"proposals"`
	Warnings            []string            `json:"warnings"`
	CheckOK             bool                `json:"check"`
	ExplicitTargetSet   bool                `json:"has_explicit_target"`
	RecommendedProfiles []string            `json:"recommended_profiles"`
	RecommendedSkills   []string            `json:"recommended_skills"`
	Agents              []string            `json:"agents"`
}

// handleProfiles 列举全部 Profile 并针对当前 Registry 校验其成员是否存在且唯一。
func (h *Handler) handleProfiles(w http.ResponseWriter, r *http.Request) {
	if !requireGET(w, r) {
		return
	}
	if h.profilesDir == "" {
		writeJSON(w, []profileItem{})
		return
	}

	loader := profile.NewLoader(h.profilesDir)
	names, err := loader.List()
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, []profileItem{})
			return
		}
		writeError(w, http.StatusInternalServerError, "listing profiles: "+err.Error())
		return
	}
	sort.Strings(names)

	// 预先扫描一次 Registry 建立内存索引：避免 P 个 Profile × K 个成员
	// 反复对磁盘做 ReadDir/Stat（原实现是 P×K 次全表查找）。
	idx := h.buildRegistryIndex()

	items := make([]profileItem, 0, len(names))
	for _, name := range names {
		p, loadErr := loader.Load(name)
		if loadErr != nil {
			items = append(items, profileItem{
				Name:   name,
				Skills: []string{},
				MCP:    []string{},
				Valid:  false,
				Issues: []string{loadErr.Error()},
			})
			continue
		}
		skills := nonNilStrings(p.Skills)
		mcps := nonNilStrings(p.MCP)
		issues := validateProfileMembers(idx, skills, mcps)
		items = append(items, profileItem{
			Name:   name,
			Skills: skills,
			MCP:    mcps,
			Valid:  len(issues) == 0,
			Issues: issues,
		})
	}
	writeJSON(w, items)
}

// registryIndex 是一次 Registry 扫描得到的只读内存索引，供 /api/profiles
// 对任意多个 Profile 成员做 O(1) 校验。
type registryIndex struct {
	// skillPaths 收集 skills 下的相对路径（category 名与 "category/name"），
	// 复现原 os.Stat(skills/<member>) 的 category 级引用兼容判据。
	skillPaths map[string]struct{}
	// skillCats 把技能名映射到其出现的全部分类（用于同名冲突检测）。
	skillCats map[string][]string
	mcpNames  map[string]struct{}
}

// buildRegistryIndex 只调用一次 ListSkills 与 ListMCP 构建索引。
// 扫描失败时退化为空索引（成员将被报告为不存在），不使整个请求失败。
func (h *Handler) buildRegistryIndex() *registryIndex {
	idx := &registryIndex{
		skillPaths: make(map[string]struct{}),
		skillCats:  make(map[string][]string),
		mcpNames:   make(map[string]struct{}),
	}
	if skills, err := h.registry.ListSkills(); err == nil {
		for cat, names := range skills {
			idx.skillPaths[cat] = struct{}{}
			for _, n := range names {
				idx.skillPaths[cat+"/"+n] = struct{}{}
				idx.skillCats[n] = append(idx.skillCats[n], cat)
			}
		}
	}
	if mcps, err := h.registry.ListMCP(); err == nil {
		for _, m := range mcps {
			idx.mcpNames[m] = struct{}{}
		}
	}
	return idx
}

// validateProfileMembers 用内存索引校验成员，错误文案与 ResolveUniqueSkill
// 保持一致（*registry.NameNotFoundError / *registry.NameConflictError）。
func validateProfileMembers(idx *registryIndex, skills, mcps []string) []string {
	issues := make([]string, 0)
	for _, s := range skills {
		if _, ok := idx.skillPaths[s]; ok {
			continue // 兼容 category 级引用
		}
		switch cats := idx.skillCats[s]; len(cats) {
		case 0:
			issues = append(issues, fmt.Sprintf("skill %q: %v", s, &registry.NameNotFoundError{Name: s}))
		case 1:
			// 唯一命中：合法。
		default:
			sorted := append([]string(nil), cats...)
			sort.Strings(sorted)
			issues = append(issues, fmt.Sprintf("skill %q: %v", s, &registry.NameConflictError{Name: s, Categories: sorted}))
		}
	}
	for _, m := range mcps {
		if _, ok := idx.mcpNames[m]; !ok {
			issues = append(issues, fmt.Sprintf("mcp %q: not found in registry", m))
		}
	}
	return issues
}

// isSafePathSegment 报告 s 是否可安全用作 Registry 下的单个路径段：
// 非空、非 "." / ".."、不含路径分隔符或 ".."、且 filepath.Base(s) == s。
func isSafePathSegment(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	if strings.ContainsAny(s, "/\\") || strings.Contains(s, "..") {
		return false
	}
	return filepath.Base(s) == s
}

// handleSkill 返回单个已注册技能的评分、Lint 发现、Origin 元数据与 SKILL.md 文本。
//
// 性能（D4）：不再调用 ListSkillDetails 做全表扫描，而是校验 name/category 为
// 安全路径段后用 FindSkillCategories 按 category 过滤定位单个技能（O(C)）；
// 评分与 Lint 由 EvaluateSkill 一次读 SKILL.md 得到，origin 只读一次，
// LastUpdated 由单次 os.Stat 得到。
func (h *Handler) handleSkill(w http.ResponseWriter, r *http.Request) {
	if !requireGET(w, r) {
		return
	}
	name := r.URL.Query().Get("name")
	category := r.URL.Query().Get("category")
	if name == "" {
		writeError(w, http.StatusBadRequest, "missing required query parameter: name")
		return
	}
	// 防路径穿越：非法路径段一律按"未找到"处理（不泄露磁盘信息）。
	if !isSafePathSegment(name) || (category != "" && !isSafePathSegment(category)) {
		writeError(w, http.StatusNotFound, fmt.Sprintf("skill %q not found in registry", name))
		return
	}

	found, err := h.registry.FindSkillCategories(name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "listing skill details: "+err.Error())
		return
	}
	matches := make([]registry.SkillMatch, 0, len(found))
	for _, m := range found {
		if category != "" && m.Category != category {
			continue
		}
		matches = append(matches, m)
	}
	if len(matches) == 0 {
		writeError(w, http.StatusNotFound, fmt.Sprintf("skill %q not found in registry", name))
		return
	}
	if len(matches) > 1 {
		writeError(w, http.StatusConflict, fmt.Sprintf("skill %q exists in multiple categories; specify category", name))
		return
	}

	match := matches[0]
	// 单次 os.Stat：既确认目标是技能目录（与 ListSkillDetails 的目录语义一致），
	// 又提供 LastUpdated。
	info, statErr := os.Stat(match.Path)
	if statErr != nil || !info.IsDir() {
		writeError(w, http.StatusNotFound, fmt.Sprintf("skill %q not found in registry", name))
		return
	}
	rel := filepath.Join(match.Category, name)
	score, lint := h.registry.EvaluateSkill(rel)
	originRead := h.registry.ReadOrigin(match.Path)
	sourceURL := ""
	if originRead.Valid && originRead.Origin.Source != "" {
		sourceURL = originRead.Origin.Source
	} else if remote := registry.SkillGitRemoteURL(match.Path); remote != "" {
		sourceURL = remote
	}

	findings := make([]lintFindingItem, 0, len(lint.Findings))
	errCount, warnCount := countLintFindings(lint)
	for _, f := range lint.Findings {
		level := "warning"
		if f.Level == registry.LintError {
			level = "error"
		}
		findings = append(findings, lintFindingItem{Level: level, Message: f.Message})
	}

	content, truncated, readErr := readSkillMarkdown(filepath.Join(match.Path, "SKILL.md"))
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		writeError(w, http.StatusInternalServerError, "reading SKILL.md: "+readErr.Error())
		return
	}

	writeJSON(w, skillDetailResponse{
		Name:        name,
		Category:    match.Category,
		Path:        match.Path,
		SourceURL:   sourceURL,
		LastUpdated: info.ModTime().UTC().Format("2006-01-02T15:04:05Z"),
		Origin: skillOriginDetail{
			HasFile:     originRead.HasFile,
			Valid:       originRead.Valid,
			UpdateClass: string(originRead.Class),
			SourceKind:  string(originRead.Origin.SourceKind),
			Source:      originRead.Origin.Source,
			Ref:         originRead.Origin.Ref,
			RefKind:     string(originRead.Origin.RefKind),
			SubPath:     originRead.Origin.SubPath,
			Commit:      originRead.Origin.Commit,
		},
		Score: score,
		Lint: skillLintDetail{
			HasErrors: lint.HasErrors(),
			Errors:    errCount,
			Warnings:  warnCount,
			Findings:  findings,
		},
		Content:          content,
		ContentTruncated: truncated,
	})
}

// handlePlan 生成指定项目的只读 Curation Plan 预览。
// 仅允许预览已登记到数据库的项目或启动 sm web 时的当前工作目录，拒绝探测任意磁盘路径。
func (h *Handler) handlePlan(w http.ResponseWriter, r *http.Request) {
	if !requireGET(w, r) {
		return
	}

	projectDir, statusCode, err := h.resolveAllowedProject(r.URL.Query().Get("project"))
	if err != nil {
		writeError(w, statusCode, err.Error())
		return
	}

	tools := h.resolvedTools()
	planner := curation.NewPlanner(h.registry.Dir(), h.profilesDir, tools, projectDir)
	plan, err := planner.PlanForProject()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "generating curation plan: "+err.Error())
		return
	}

	agentNames := make([]string, 0, len(tools))
	for _, t := range tools {
		agentNames = append(agentNames, t.Name)
	}
	proposals := plan.Proposals
	if proposals == nil {
		proposals = []curation.Proposal{}
	}

	writeJSON(w, planResponse{
		Project:             plan.Project,
		Baseline:            plan.Baseline,
		Bootstrap:           plan.Bootstrap,
		Proposals:           proposals,
		Warnings:            nonNilStrings(plan.Warnings),
		CheckOK:             plan.CheckOK,
		ExplicitTargetSet:   plan.ExplicitTargetSet,
		RecommendedProfiles: nonNilStrings(plan.RecommendedProfiles),
		RecommendedSkills:   nonNilStrings(plan.RecommendedSkills),
		Agents:              agentNames,
	})
}

func (h *Handler) resolveAllowedProject(requested string) (string, int, error) {
	allowed := make(map[string]string) // canonical -> original path
	addAllowed := func(p string) {
		if p == "" {
			return
		}
		allowed[canonicalPath(p)] = p
	}

	addAllowed(h.currentProject)
	if h.database != nil {
		projects, err := h.database.GetAllProjects()
		if err != nil {
			return "", http.StatusInternalServerError, fmt.Errorf("listing projects: %w", err)
		}
		for _, p := range projects {
			addAllowed(p.Path)
		}
	}

	target := requested
	if target == "" {
		if h.currentProject == "" {
			return "", http.StatusBadRequest, errors.New("missing required query parameter: project")
		}
		target = h.currentProject
	}

	matched, ok := allowed[canonicalPath(target)]
	if !ok {
		return "", http.StatusForbidden, errors.New("project path is not a registered project or active workspace")
	}

	info, err := os.Stat(matched)
	if err != nil {
		if os.IsNotExist(err) {
			return "", http.StatusNotFound, fmt.Errorf("project directory does not exist: %s", matched)
		}
		return "", http.StatusInternalServerError, fmt.Errorf("checking project directory: %w", err)
	}
	if !info.IsDir() {
		return "", http.StatusBadRequest, fmt.Errorf("project path is not a directory: %s", matched)
	}
	return matched, http.StatusOK, nil
}

func (h *Handler) resolvedTools() []tool.Tool {
	if h.detectTools != nil {
		return h.detectTools()
	}
	detected := tool.DetectInstalled(tool.AllTools())
	if len(detected) == 0 {
		return tool.DefaultTools()
	}
	return detected
}

func countLintFindings(lint *registry.LintResult) (errCount, warnCount int) {
	if lint == nil {
		return 0, 0
	}
	for _, f := range lint.Findings {
		if f.Level == registry.LintError {
			errCount++
		} else {
			warnCount++
		}
	}
	return errCount, warnCount
}

func readSkillMarkdown(path string) (content string, truncated bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxSkillContentBytes+1))
	if err != nil {
		return "", false, err
	}
	if len(data) <= maxSkillContentBytes {
		return string(data), false, nil
	}
	cut := maxSkillContentBytes
	for cut > 0 && !utf8.RuneStart(data[cut]) {
		cut--
	}
	return string(data[:cut]), true, nil
}

func canonicalPath(p string) string {
	abs, err := filepath.Abs(filepath.Clean(p))
	if err != nil {
		return filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

func nonNilStrings(items []string) []string {
	if items == nil {
		return []string{}
	}
	return items
}
