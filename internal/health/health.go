// Package health 提供安装完整性的窄只读扫描：失效/孤立符号链接与丢失的项目记录。
// 扫描本身只读，不修复；问题与 IO 错误分开返回，由调用方决定呈现与修复方式，
// 避免 CLI 与 Web 各自实现分类而出现结论分叉。
package health

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/woyin/skills-manager/internal/symlink"
)

// IssueType 是完整性问题的稳定分类；取值同时用于 CLI 文案与 Web JSON 的 type 字段。
type IssueType string

const (
	// IssueBrokenSymlink 表示符号链接目标已不存在。
	IssueBrokenSymlink IssueType = "broken_symlink"
	// IssueOrphanedSymlink 表示符号链接目标不在 Registry 根内，即非 sm 管理的链接。
	IssueOrphanedSymlink IssueType = "orphaned_symlink"
	// IssueMissingProject 表示数据库记录的项目目录已不在磁盘上。
	IssueMissingProject IssueType = "missing_project"
)

// Issue 是一条完整性问题。同一 Type+Path 在报告中只出现一次。
type Issue struct {
	Type IssueType
	Path string
}

// Report 是一次扫描发现的问题集合。IO 错误不进入 Report，而是由 Scan 返回。
type Report struct {
	Issues []Issue
}

// Scan 扫描 dirs 中的符号链接与 knownProjects 记录的项目目录。
//
// 链接判定在扫描边界自行保留错误：Lstat 决定条目类型，Readlink 读目标，
// Stat 跟随目标。目标不存在才算 broken；EACCES、ELOOP 等其他错误直接返回，
// 避免把“暂时不可访问”误报为失效并让 --fix 删除仍有效的链接。
//
// dirs 由调用方解析（CLI 与 Web 都必须使用 tool.GetGlobalSkillDir），重复目录只扫一次。
// registryDir 是 Registry 根，用于判定链接是否仍受 sm 管理。
// 目录不存在视为健康跳过；读目录、读链接或 Stat 的其他错误立即返回，调用方不得
// 把它当成健康状态。符号链接按 broken 优先于 orphaned 分类。
type scanResult struct {
	issues []Issue
	err    error
}

func Scan(dirs []string, registryDir string, knownProjects []string) (Report, error) {
	seenDirs := make(map[string]bool, len(dirs))
	cleanDirs := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		key := filepath.Clean(dir)
		if seenDirs[key] {
			continue
		}
		seenDirs[key] = true
		cleanDirs = append(cleanDirs, dir)
	}

	tasks := make([]func() scanResult, 0, len(cleanDirs)+len(knownProjects))
	for _, dir := range cleanDirs {
		dir := dir
		tasks = append(tasks, func() scanResult { return scanDir(dir, registryDir) })
	}
	for _, project := range knownProjects {
		if project == "" {
			continue
		}
		project := project
		tasks = append(tasks, func() scanResult { return scanProject(project) })
	}

	results := make([]scanResult, len(tasks))
	if len(tasks) <= 1 {
		for i, task := range tasks {
			results[i] = task()
		}
	} else {
		var wg sync.WaitGroup
		wg.Add(len(tasks))
		for i, task := range tasks {
			i, task := i, task
			go func() {
				defer wg.Done()
				results[i] = task()
			}()
		}
		wg.Wait()
	}

	report := Report{}
	seenIssues := make(map[Issue]bool)
	for _, res := range results {
		if res.err != nil {
			return Report{}, res.err
		}
		for _, issue := range res.issues {
			if seenIssues[issue] {
				continue
			}
			seenIssues[issue] = true
			report.Issues = append(report.Issues, issue)
		}
	}

	return report, nil
}

func scanDir(dir, registryDir string) scanResult {
	var res scanResult
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return res
		}
		res.err = fmt.Errorf("reading skill directory %s: %w", dir, err)
		return res
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())

		// DirEntry.Type 快速路径：已知非符号链接条目直接跳过，
		// 避免每个普通文件/目录都触发一次 Lstat。
		if typ := entry.Type(); typ != 0 && typ&os.ModeSymlink == 0 {
			continue
		}

		// 用 Lstat（entry.Info）取得条目本身的状态，不吞错误；
		// symlink.IsSymlink/Verify 把 Lstat/Stat 的 EACCES、ELOOP 等
		// IO 错误折叠成 false，会把“暂时读不到”误报为 broken。
		info, err := entry.Info()
		if err != nil {
			res.err = fmt.Errorf("inspecting %s: %w", path, err)
			return res
		}
		if info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		if _, err := os.Readlink(path); err != nil {
			res.err = fmt.Errorf("reading symlink %s: %w", path, err)
			return res
		}
		if _, err := os.Stat(path); err != nil {
			// 只有真正的“目标不存在”才是 broken；权限、循环链接
			// 等 IO 错误必须上报，调用方不得当成健康或可删除。
			if !os.IsNotExist(err) {
				res.err = fmt.Errorf("resolving symlink %s: %w", path, err)
				return res
			}
			res.issues = append(res.issues, Issue{Type: IssueBrokenSymlink, Path: path})
			continue
		}
		// 分类沿用既有 lexical 契约：目标是否落在 Registry 根内。
		if !symlink.PointInside(path, registryDir) {
			res.issues = append(res.issues, Issue{Type: IssueOrphanedSymlink, Path: path})
		}
	}
	return res
}

func scanProject(project string) scanResult {
	var res scanResult
	if _, err := os.Stat(project); err != nil {
		if os.IsNotExist(err) {
			res.issues = append(res.issues, Issue{Type: IssueMissingProject, Path: project})
			return res
		}
		res.err = fmt.Errorf("checking project directory %s: %w", project, err)
	}
	return res
}
