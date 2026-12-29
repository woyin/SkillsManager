package curation

import (
	"os"
	"path/filepath"
	"sort"

	"github.com/woyin/skills-manager/internal/profile"
	"github.com/woyin/skills-manager/internal/project"
	"github.com/woyin/skills-manager/internal/registry"
	"github.com/woyin/skills-manager/internal/tool"
)

// InstalledSkill 描述项目某代理目录下一个已安装的技能实体。
type InstalledSkill struct {
	Agent string
	Name  string
	Path  string
	Kind  string // symlink | copy | other
	// LinkInstall 为该实体是 Link Install（符号链接且目标在注册表内）。
	LinkInstall bool
	// Agents 是共享同一物理路径的全部代理名（项目级 .agents/skills 等）。
	// Agent 为其中首个；任一共享代理登记为 owned 即视为 owned。
	Agents []string
}

// Planner 为项目生成 Curation Plan。操作注册表、profiles、项目工具集。
type Planner struct {
	registry   *registry.Registry
	profiles   *profile.Loader
	tools      []tool.Tool
	projectDir string
}

// NewPlanner 返回一个 Planner。
func NewPlanner(registryDir, profilesDir string, tools []tool.Tool, projectDir string) *Planner {
	return &Planner{
		registry:   registry.New(registryDir),
		profiles:   profile.NewLoader(profilesDir),
		tools:      tools,
		projectDir: projectDir,
	}
}

// Plan 是策划结果：baseline、proposals、check 状态、bootstrap 标记。
type Plan struct {
	Project           string     `json:"project"`
	Baseline          *Baseline  `json:"baseline"`
	Bootstrap         bool       `json:"bootstrap"`
	Proposals         []Proposal `json:"proposals"`
	Warnings          []string   `json:"warnings,omitempty"`
	CheckOK           bool       `json:"check"`
	ExplicitTargetSet bool       `json:"has_explicit_target"`
	// 下面供 bootstrap 的本地证据建议（ADR 0027/0028）。
	RecommendedProfiles []string `json:"recommended_profiles,omitempty"`
	RecommendedSkills   []string `json:"recommended_skills,omitempty"`

	// registryDir 供 Apply 校验新增实体真身是否落在注册表内（不序列化）。
	registryDir string
}

// PlanForProject 生成计划。resolveProfile 展开 profile 里引用的技能名
// （profile 名 → 其 Skills），可为 nil 表示不解锁/禁用。当 .sm.json 已有
// 显式 profile 时的展开由调用方提供，否则留空。
func (p *Planner) PlanForProject() (*Plan, error) {
	pm := project.NewManager(p.projectDir)
	config, err := pm.Load()
	if err != nil {
		return nil, err
	}

	bl := &Baseline{
		Profile:    config.Profile,
		Skills:     config.Skills,
		MCP:        config.MCP,
		HasProfile: config.Profile != "",
	}
	// 一个已设置 Curation 块（managed/baseline）的项目曾有过显式目标
	//（ADR 0028）：不再视为 bootstrap，即便顶层 profile/skills 为空。
	curatedProject := config.Curation != nil
	if curatedProject && len(config.Skills) == 0 && config.Profile == "" && config.Curation.Baseline != nil {
		bl = &Baseline{
			Profile:    config.Curation.Baseline.Profile,
			Skills:     config.Curation.Baseline.Skills,
			MCP:        config.Curation.Baseline.MCP,
			HasProfile: config.Curation.Baseline.Profile != "",
		}
	}
	isBootstrap := bl.IsBootstrap() && !curatedProject
	plan := &Plan{
		Project:   p.projectDir,
		Baseline:  bl,
		Bootstrap: isBootstrap,
	}
	plan.ExplicitTargetSet = !isBootstrap

	plan.registryDir = p.registry.Dir()
	installed := p.scanProjectInstalls()

	// 展开 profile 引用的技能。
	profileSkills, pierr := p.expandProfile(bl.Profile)
	if pierr != nil && bl.HasProfile {
		plan.Warnings = append(plan.Warnings, "profile "+bl.Profile+": "+pierr.Error())
	}
	targetSkills := bl.ExpandSkillNames(profileSkills)

	// bootstrap（无显式目标）：只给建议，不产生 add/remove。
	if isBootstrap {
		p.fillRecommendations(plan)
		plan.CheckOK = true
		return plan, nil
	}

	p.buildProposals(plan, installed, targetSkills, config)
	plan.CheckOK = !plan.HasUnsatisfiedRequired()
	return plan, nil
}

// fillRecommendations 为 bootstrap 计划填充推荐 profiles 与 skills。
func (p *Planner) fillRecommendations(plan *Plan) {
	if profiles, err := p.profiles.List(); err == nil {
		plan.RecommendedProfiles = profiles
	}
	if skills, err := p.registry.ListSkills(); err == nil {
		plan.RecommendedSkills = skills[registry.Global]
	}
}

// buildProposals 判定每条已装实体的归属（ADR 0023），并提议添加缺失的
// baseline 成员。
func (p *Planner) buildProposals(plan *Plan, installed []InstalledSkill, targetSkills []string, config *project.Config) {
	for _, inst := range installed {
		plan.Proposals = append(plan.Proposals, classifyInstalled(inst, targetSkills, config))
	}

	// 提议添加缺失的 baseline 成员。
	for _, name := range targetSkills {
		if !installedForName(installed, name) {
			plan.Proposals = append(plan.Proposals, Proposal{
				Action: ActionAdd,
				Skill:  name,
				Reason: "in baseline but not installed",
			})
		}
	}
}

// classifyInstalled 按归属规则把一条已装实体分类为 Proposal。
func classifyInstalled(inst InstalledSkill, targetSkills []string, config *project.Config) Proposal {
	inBaseline := contains(targetSkills, inst.Name)
	// 共享目录的实体可能登记在任一共享代理名下：任一命中即视为 owned。
	owned := config.Curation != nil && config.Curation.IsOwned(inst.Agent, inst.Name)
	if !owned && config.Curation != nil {
		for _, agent := range inst.Agents {
			if config.Curation.IsOwned(agent, inst.Name) {
				owned = true
				break
			}
		}
	}
	pp := Proposal{
		Skill:  inst.Name,
		Agent:  inst.Agent,
		Path:   inst.Path,
		agents: append([]string(nil), inst.Agents...),
	}
	switch {
	case inBaseline:
		pp.Action = ActionLeave
		pp.Reason = "in baseline"
	case !inst.LinkInstall:
		pp.Action = ActionLeave
		pp.Reason = "not in baseline; not an owned Link Install (left in place)"
	case owned:
		pp.Action = ActionRemove
		pp.Reason = "not in baseline"
		pp.Owned = true
	default:
		pp.Action = ActionRemove
		pp.Reason = "not in baseline; unowned Link Install (cleanup candidate, not auto-removable)"
		pp.Owned = false
	}
	return pp
}

// expandProfile 返回 profile 引用的技能名；profile 名称空或加载失败返回 (nil, err)。
func (p *Planner) expandProfile(name string) ([]string, error) {
	if name == "" {
		return nil, nil
	}
	prof, err := p.profiles.Load(name)
	if err != nil {
		return nil, err
	}
	return prof.Skills, nil
}

func installedForName(installed []InstalledSkill, name string) bool {
	for _, i := range installed {
		if i.Name == name {
			return true
		}
	}
	return false
}

// HasUnsatisfiedRequired 报告是否存在必须满足而未满足的必要项。
// `sm plan --check` 唯一使 CI 失败的真值源：任一处于 baseline 的成员尚
// 未安装（即有 ADD 拟改）即视为未满足。这与帮助文本"unless the plan is
// satisfied"及 ADR 0025 的 --check 语义一致。
func (pl *Plan) HasUnsatisfiedRequired() bool {
	for _, pr := range pl.Proposals {
		if pr.Action == ActionAdd {
			return true
		}
	}
	return false
}

// NeedsAction 报告计划是否包含需要用户动作的项（add 或 owned remove）。
func (pl *Plan) NeedsAction() bool {
	for _, pr := range pl.Proposals {
		if pr.Action != ActionLeave {
			return true
		}
	}
	return false
}

// scanProjectInstalls 扫描各工具项目级目录下的已装实体。
// 共享同一目录的多个工具（如 .agents/skills）只产出一条记录：避免同一物理实体
// 被重复提案与重复移除；共享代理名收集在 Agents 中供 ownership 判定。
func (p *Planner) scanProjectInstalls() []InstalledSkill {
	regRoot, err := filepath.Abs(p.registry.Dir())
	if err != nil {
		regRoot = p.registry.Dir()
	}

	// 先按目录路径去重：多个工具共享同一项目技能目录（如 .agents/skills）
	// 时只遍历一次，并把共享代理名收集到 Agents。
	type dirGroup struct {
		dir    string
		agents []string
	}
	var groups []dirGroup
	groupIdx := map[string]int{}
	for _, t := range p.tools {
		dir := tool.GetProjectSkillDir(t, p.projectDir)
		if dir == "" {
			continue
		}
		key := filepath.Clean(dir)
		if i, ok := groupIdx[key]; ok {
			groups[i].agents = appendUnique(groups[i].agents, t.Name)
			continue
		}
		groupIdx[key] = len(groups)
		groups = append(groups, dirGroup{dir: key, agents: []string{t.Name}})
	}

	var out []InstalledSkill
	for _, g := range groups {
		entries, err := os.ReadDir(g.dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.Name() == ".gitkeep" {
				continue
			}
			linkPath := filepath.Join(g.dir, e.Name())
			info, err := os.Lstat(linkPath)
			if err != nil {
				continue
			}
			inst := InstalledSkill{
				Agent:  g.agents[0],
				Name:   e.Name(),
				Path:   linkPath,
				Agents: append([]string(nil), g.agents...),
			}
			if info.Mode()&os.ModeSymlink != 0 {
				inst.Kind = "symlink"
				inst.LinkInstall = symlinkPointsInsideAbs(linkPath, regRoot)
			} else {
				inst.Kind = "other"
			}
			out = append(out, inst)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Agent != out[j].Agent {
			return out[i].Agent < out[j].Agent
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// symlinkPointsInside 判断 linkPath 为符号链接且目标落在 root 之内。
func symlinkPointsInside(linkPath, root string) bool {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	return symlinkPointsInsideAbs(linkPath, absRoot)
}

// symlinkPointsInsideAbs 同 symlinkPointsInside，但 root 由调用方预先解析为
// 绝对路径，避免批量扫描时对每个条目重复计算。
func symlinkPointsInsideAbs(linkPath, absRoot string) bool {
	target, err := os.Readlink(linkPath)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(linkPath), target)
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return false
	}
	return rel != ".." && rel != "." && !isParentRel(rel)
}

func isParentRel(rel string) bool {
	return len(rel) >= 3 && rel[:3] == ".."+string(os.PathSeparator)
}

// appendUnique 追加不重复的代理名。
func appendUnique(items []string, v string) []string {
	for _, i := range items {
		if i == v {
			return items
		}
	}
	return append(items, v)
}
