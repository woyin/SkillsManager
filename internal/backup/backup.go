// Package backup 创建、列举、还原 sm 配置的 tar.gz 备份。
//
// 备份内容包括：数据库（sm.db）、注册表、profiles。
// 还原前会自动创建一份 pre-restore 备份，避免误覆盖。
package backup

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Manager 创建、列举、还原 sm 的注册表/profiles/数据库的 tar.gz 备份。
type Manager struct {
	dataDir     string
	registryDir string
	profilesDir string
}

// BackupInfo 描述磁盘上一个备份归档。
type BackupInfo struct {
	Name      string    `json:"name"`
	Timestamp time.Time `json:"timestamp"`
	Size      int64     `json:"size"`
	Path      string    `json:"path"`
}

// metadata 是嵌入在每个备份归档中的 JSON 清单。
type metadata struct {
	Name      string    `json:"name"`
	Timestamp time.Time `json:"timestamp"`
	Version   string    `json:"version"`
}

// New 构造一个指向给定 data/registry/profiles 目录的 Manager。
func New(dataDir, registryDir, profilesDir string) *Manager {
	return &Manager{
		dataDir:     dataDir,
		registryDir: registryDir,
		profilesDir: profilesDir,
	}
}

// backupsDir 返回备份归档所在目录（<dataDir>/backups）。
func (m *Manager) backupsDir() string {
	return filepath.Join(m.dataDir, "backups")
}

// Backup 创建一份新备份；name 为空时按时间戳自动生成。
// 返回归档绝对路径。
func (m *Manager) Backup(name string) (string, error) { return m.backup(name, false) }

func (m *Manager) backup(name string, allowMissingRoots bool) (string, error) {
	if err := os.MkdirAll(m.backupsDir(), 0755); err != nil {
		return "", fmt.Errorf("creating backups directory: %w", err)
	}

	if name == "" {
		name = timestampName("backup")
	}
	if filepath.Base(name) != name || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return "", fmt.Errorf("invalid backup name %q", name)
	}
	archivePath := filepath.Join(m.backupsDir(), name+".tar.gz")
	file, err := os.CreateTemp(m.backupsDir(), ".backup-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	bw := bufio.NewWriterSize(file, 256<<10)
	gw, err := gzip.NewWriterLevel(bw, gzip.BestSpeed)
	if err != nil {
		_ = file.Close()
		return "", err
	}
	tw := tar.NewWriter(gw)
	// Publish only after every layer has flushed successfully.
	err = errors.Join(m.writeArchive(tw, name, allowMissingRoots), tw.Close(), gw.Close(), bw.Flush(), file.Sync(), file.Close())
	if err != nil {
		return "", err
	}
	if err = os.Rename(file.Name(), archivePath); err != nil {
		return "", err
	}
	return archivePath, nil
}

func timestampName(prefix string) string {
	return prefix + "-" + time.Now().Format("20060102-150405.000000000")
}
func (m *Manager) writeArchive(tw *tar.Writer, name string, allowMissingRoots bool) error {
	if err := addJSONToTar(tw, "metadata.json", metadata{Name: name, Timestamp: time.Now(), Version: "1.0"}); err != nil {
		return err
	}
	dbPath := filepath.Join(m.dataDir, "sm.db")
	if _, err := os.Stat(dbPath); err == nil {
		dir, err := os.MkdirTemp("", "sm-db-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		snapshot := filepath.Join(dir, "sm.db")
		if err = copyDatabase(dbPath, snapshot); err != nil {
			if corruptDatabase(err) {
				return fmt.Errorf("snapshot database: %w: %w", errIntegrity, err)
			}
			return fmt.Errorf("snapshot database: %w", err)
		}
		if err = addFileToTar(tw, "data/sm.db", snapshot, make([]byte, copyBufferSize)); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	for _, root := range []struct{ prefix, path string }{{"registry", m.registryDir}, {"profiles", m.profilesDir}} {
		// An absent root has nothing to preserve before first restore. A file disappearing during the walk is still an error.
		if allowMissingRoots {
			if _, err := os.Lstat(root.path); os.IsNotExist(err) {
				continue
			}
		}
		if err := addDirToTar(tw, root.prefix, root.path); err != nil {
			return fmt.Errorf("adding %s: %w", root.prefix, err)
		}
	}
	return nil
}

// resolveTargetPath 把 tar 条目名映射到落盘路径。返回 ok=false 表示该条目
// 应跳过（metadata.json 或未知前缀）；路径逃逸目标目录时返回错误。
// 兼容旧版 Windows 归档中带反斜杠的条目名，先归一化为 '/' 再映射本地路径。
func (m *Manager) resolveTargetPath(name string) (string, bool, error) {
	normalized := strings.ReplaceAll(name, "\\", "/")
	var targetPath, baseDir string
	switch {
	case normalized == "metadata.json":
		return "", false, nil
	case normalized == "data/sm.db":
		targetPath, baseDir = filepath.Join(m.dataDir, filepath.FromSlash(strings.TrimPrefix(normalized, "data/"))), m.dataDir
	case strings.HasPrefix(normalized, "registry/"):
		targetPath, baseDir = filepath.Join(m.registryDir, filepath.FromSlash(strings.TrimPrefix(normalized, "registry/"))), m.registryDir
	case strings.HasPrefix(normalized, "profiles/"):
		targetPath, baseDir = filepath.Join(m.profilesDir, filepath.FromSlash(strings.TrimPrefix(normalized, "profiles/"))), m.profilesDir
	default:
		return "", false, nil
	}
	if !isSubPath(targetPath, baseDir) {
		return "", false, fmt.Errorf("refusing to extract %q: path escapes target directory", name)
	}
	return targetPath, true, nil
}

// List 返回全部备份，按时间倒序。
func (m *Manager) List() ([]BackupInfo, error) {
	backupsDir := m.backupsDir()
	if _, err := os.Stat(backupsDir); os.IsNotExist(err) {
		return nil, nil
	}

	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		return nil, fmt.Errorf("reading backups directory: %w", err)
	}

	var backups []BackupInfo
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".tar.gz") {
			continue
		}

		info, err := entry.Info()
		if err != nil {
			continue
		}

		name := strings.TrimSuffix(entry.Name(), ".tar.gz")
		backups = append(backups, BackupInfo{
			Name:      name,
			Timestamp: info.ModTime(),
			Size:      info.Size(),
			Path:      filepath.Join(backupsDir, entry.Name()),
		})
	}

	// 按时间倒序，最新的在前；同时间戳时按名称倒序作确定性 tiebreaker
	// （自动生成的名称按时间命名，名称倒序即时间倒序；自定义名避免不稳定排序）。
	sort.Slice(backups, func(i, j int) bool {
		if backups[i].Timestamp.Equal(backups[j].Timestamp) {
			return backups[i].Name > backups[j].Name
		}
		return backups[i].Timestamp.After(backups[j].Timestamp)
	})

	return backups, nil
}

// Rotate 仅保留最新的 keepN 个备份，删除其余。
func (m *Manager) Rotate(keepN int) error {
	backups, err := m.List()
	if err != nil {
		return err
	}

	if len(backups) <= keepN {
		return nil
	}

	// 删除较旧的备份。
	toDelete := backups[keepN:]
	for _, b := range toDelete {
		if err := os.Remove(b.Path); err != nil {
			return fmt.Errorf("deleting backup %s: %w", b.Name, err)
		}
	}

	return nil
}

// FindByName 按名查找备份；未找到返回错误。
func (m *Manager) FindByName(name string) (*BackupInfo, error) {
	backups, err := m.List()
	if err != nil {
		return nil, err
	}

	for _, b := range backups {
		if b.Name == name {
			return &b, nil
		}
	}

	return nil, fmt.Errorf("backup not found: %s", name)
}

// FindLatest 返回最新备份；无备份时返回错误。
func (m *Manager) FindLatest() (*BackupInfo, error) {
	backups, err := m.List()
	if err != nil {
		return nil, err
	}

	if len(backups) == 0 {
		return nil, fmt.Errorf("no backups found")
	}

	return &backups[0], nil
}

// addDirToTar 把 dir 整棵树加入 tar（前缀 prefix）。
// 跳过 .git 与 node_modules 目录；保留隐藏文件（如 .mcp.json、.gitkeep），
// 因为它们承载注册表还原所需的数据。
func addDirToTar(tw *tar.Writer, prefix, dir string) error {
	buf := make([]byte, copyBufferSize)
	return filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}

		// 跳过版本控制与依赖目录（整棵子树）。
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}

		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("unsupported backup entry: %s", path)
		}

		relPath, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}

		name := filepath.ToSlash(filepath.Join(prefix, relPath))
		return addFileToTar(tw, name, path, buf)
	})
}

const copyBufferSize = 256 << 10

// addFileToTar 把单个文件加入 tar。
func addFileToTar(tw *tar.Writer, name, path string, buf []byte) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return err
	}

	header := &tar.Header{
		Name:    name,
		Size:    info.Size(),
		Mode:    int64(info.Mode()),
		ModTime: info.ModTime(),
	}

	if err := tw.WriteHeader(header); err != nil {
		return err
	}

	if len(buf) == 0 {
		buf = make([]byte, copyBufferSize)
	}
	_, err = io.CopyBuffer(tw, file, buf)
	return err
}

// addJSONToTar 把任意 JSON 可序列化值加入 tar。
func addJSONToTar(tw *tar.Writer, name string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}

	header := &tar.Header{
		Name: name,
		Size: int64(len(data)),
		Mode: 0644,
	}

	if err := tw.WriteHeader(header); err != nil {
		return err
	}

	_, err = tw.Write(data)
	return err
}

func isSubPath(target, base string) bool {
	rel, err := filepath.Rel(base, target)
	return err == nil && rel != "." && filepath.IsLocal(rel)
}
