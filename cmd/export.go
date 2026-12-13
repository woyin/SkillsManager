// cmd/export.go 实现 `sm export`：把配置导出为 JSON。
// 含注册表、profiles、prompts、projects；可用 --include 选择性导出。

package cmd

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/woyin/skills-manager/internal/db"
	"github.com/woyin/skills-manager/internal/profile"
	"github.com/woyin/skills-manager/internal/prompt"
	"github.com/woyin/skills-manager/internal/registry"
)

var (
	exportOutput  string
	exportInclude string
)

// ExportData 是 sm 配置导出 JSON 的磁盘形状：注册表 skills/MCP、profiles、prompts、projects。
type ExportData struct {
	Version    string                           `json:"version"`
	ExportedAt time.Time                        `json:"exported_at"`
	Skills     map[string][]registry.ItemDetail `json:"skills,omitempty"`
	MCP        []registry.ItemDetail            `json:"mcp,omitempty"`
	Profiles   map[string]*profile.Config       `json:"profiles,omitempty"`
	Prompts    map[string]*prompt.PromptSet     `json:"prompts,omitempty"`
	Projects   []db.Project                     `json:"projects,omitempty"`
}

var exportCmd = &cobra.Command{
	Use:   "export",
	Short: "Export configuration to JSON",
	Long: `Export SkillsManager configuration to a JSON file.
Includes registry contents, profiles, and project records.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		include := parseIncludeFlags(exportInclude)
		data, err := buildExportData(include)
		if err != nil {
			return err
		}

		// 序列化为 JSON
		jsonData, err := json.MarshalIndent(data, "", "  ")
		if err != nil {
			return fmt.Errorf("marshaling JSON: %w", err)
		}

		// 输出
		if exportOutput == "" || exportOutput == "-" {
			fmt.Println(string(jsonData))
		} else {
			if err := os.WriteFile(exportOutput, jsonData, 0644); err != nil {
				return fmt.Errorf("writing file: %w", err)
			}
			fmt.Printf("✓ Exported to %s\n", exportOutput)
		}

		return nil
	},
}

// 按 include 标志构建导出数据。

func buildExportData(include map[string]bool) (*ExportData, error) {
	data := &ExportData{
		Version:    "1.0",
		ExportedAt: time.Now(),
	}

	if include["registry"] {
		if err := exportRegistry(data); err != nil {
			return nil, err
		}
	}
	if include["profiles"] {
		if err := exportProfiles(data); err != nil {
			return nil, err
		}
	}
	if include["prompts"] {
		if err := exportPrompts(data); err != nil {
			return nil, err
		}
	}
	if include["projects"] {
		exportProjects(data)
	}

	return data, nil
}

// exportRegistry 导出注册表 skills 与 MCP。
//
// 来源地址来自每个技能的 origin 元数据：Registry 技能副本不含 .git（拷贝时
// 被跳过），只看 .git/config 会把所有已注册技能的 source_url 导成空值。
// 写盘前抹掉 URL 内嵌凭证，避免可分享的导出文件泄露 token。
func exportRegistry(data *ExportData) error {
	reg := registry.New(RegistryDir)

	skills, err := reg.ListSkillDetails()
	if err != nil {
		return fmt.Errorf("listing skills: %w", err)
	}
	for category, items := range skills {
		for i := range items {
			items[i].SourceURL = redactSourceCredentials(items[i].SourceURL)
		}
		skills[category] = items
	}
	data.Skills = skills
	warnUnreconstructibleSkills(skills)

	mcp, err := reg.ListMCPDetails()
	if err != nil {
		return fmt.Errorf("listing MCP: %w", err)
	}
	for i := range mcp {
		mcp[i].SourceURL = redactSourceCredentials(mcp[i].SourceURL)
	}
	data.MCP = mcp
	return nil
}

// warnUnreconstructibleSkills 逐条提示没有来源的技能：这类条目会被导出，但
// sm import 会明确拒绝而不是静默跳过，所以导出时就告知后果与离线搬运方式。
func warnUnreconstructibleSkills(skills map[string][]registry.ItemDetail) {
	categories := make([]string, 0, len(skills))
	for category := range skills {
		categories = append(categories, category)
	}
	sort.Strings(categories)
	for _, category := range categories {
		for _, s := range skills[category] {
			if s.SourceURL != "" {
				continue
			}
			fmt.Fprintf(os.Stderr, "warning: skill %s/%s has no source metadata; `sm import` will refuse it. "+
				"Re-add it with `sm add <source>`, or move the files offline with `sm sync export <bundle> --skill %s --apply`.\n",
				category, s.Name, s.Name)
		}
	}
}

// tokenQueryKeys 是 URL 查询串里常见的凭证参数名（GitLab/GitHub 等）。
var tokenQueryKeys = []string{"access_token", "token", "private_token", "auth", "x-access-token"}

// 移除来源 URL 里的用户信息与常见 token 查询参数，避免把凭证写进可分享的
// 导出文件。本地路径与 scp 形态（git@host:path）不含凭证，原样返回。
func redactSourceCredentials(source string) string {
	if source == "" {
		return ""
	}
	u, err := url.Parse(source)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return stripURLCredentialsText(source)
	}
	changed := false
	if u.User != nil {
		u.User = nil
		changed = true
	}
	if q := u.Query(); len(q) > 0 {
		dirty := false
		for _, key := range tokenQueryKeys {
			if q.Has(key) {
				q.Del(key)
				dirty = true
			}
		}
		if dirty {
			u.RawQuery = q.Encode()
			changed = true
		}
	}
	if !changed {
		return source
	}
	return u.String()
}

// stripURLCredentialsText 处理 url.Parse 拒绝的畸形 URL（例如密码含 { } 等
// 非法字符）：按 "scheme://userinfo@host" 的文本形态去掉 userinfo。
func stripURLCredentialsText(source string) string {
	schemeEnd := strings.Index(source, "://")
	if schemeEnd < 0 {
		return source
	}
	rest := source[schemeEnd+3:]
	at := strings.Index(rest, "@")
	if at < 0 {
		return source
	}
	// userinfo 不能跨路径分隔符，否则 @ 属于路径而非凭证。
	if slash := strings.Index(rest, "/"); slash >= 0 && slash < at {
		return source
	}
	return source[:schemeEnd+3] + rest[at+1:]
}

// exportProfiles 导出全部 profiles。
func exportProfiles(data *ExportData) error {
	loader := profile.NewLoader(ProfilesDir)
	names, err := loader.List()
	if err != nil {
		return fmt.Errorf("listing profiles: %w", err)
	}

	data.Profiles = make(map[string]*profile.Config)
	for _, name := range names {
		p, err := loader.Load(name)
		if err != nil {
			continue
		}
		data.Profiles[name] = p
	}
	return nil
}

// exportPrompts 导出全部 prompt sets。
func exportPrompts(data *ExportData) error {
	manager := prompt.NewManager(filepath.Join(RegistryDir, "prompts"))
	names, err := manager.List()
	if err != nil {
		return fmt.Errorf("listing prompt sets: %w", err)
	}

	data.Prompts = make(map[string]*prompt.PromptSet)
	for _, name := range names {
		ps, err := manager.Load(name)
		if err != nil {
			continue
		}
		data.Prompts[name] = ps
	}
	return nil
}

// exportProjects 导出数据库中的 projects（数据库不存在时静默跳过）。
func exportProjects(data *ExportData) {
	if _, err := os.Stat(dbPath()); err != nil {
		return
	}
	database, err := openDB()
	if err != nil {
		return
	}
	defer database.Close()
	if projects, err := database.GetAllProjects(); err == nil {
		data.Projects = projects
	}
}

// 解析 --include 逗号分隔列表，返回各分项是否包含的 map。

func parseIncludeFlags(include string) map[string]bool {
	result := map[string]bool{
		"registry": true,
		"profiles": true,
		"prompts":  true,
		"projects": true,
	}

	if include == "" {
		return result
	}

	// 全部重置为 false
	for k := range result {
		result[k] = false
	}

	// 把指定的项置为 true
	for _, name := range strings.Split(include, ",") {
		name = strings.TrimSpace(name)
		if _, ok := result[name]; ok {
			result[name] = true
		}
	}

	return result
}

func init() {
	exportCmd.Flags().StringVarP(&exportOutput, "output", "o", "", "Output file path (default: stdout)")
	exportCmd.Flags().StringVar(&exportInclude, "include", "", "Comma-separated list of items to export: registry,profiles,prompts,projects (default: all)")

	rootCmd.AddCommand(exportCmd)
}
