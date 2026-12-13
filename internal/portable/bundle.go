// Package portable implements the versioned, offline skill and profile bundle.
package portable

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/woyin/skills-manager/internal/profile"
	"github.com/woyin/skills-manager/internal/registry"
)

const (
	version     = 1
	maxBundle   = 64 << 20
	localSource = "local-snapshot"
)

type Bundle struct {
	Version  int            `json:"version"`
	Skills   []Skill        `json:"skills"`
	Profiles []NamedProfile `json:"profiles"`
}

type Skill struct {
	Name     string  `json:"name"`
	Category string  `json:"category"`
	Files    []Entry `json:"files"`
}

type Entry struct {
	Path       string `json:"path"`
	Dir        bool   `json:"directory,omitempty"`
	Executable bool   `json:"executable,omitempty"`
	Data       []byte `json:"data,omitempty"`
}

type NamedProfile struct {
	Name    string          `json:"name"`
	Profile profile.Profile `json:"profile"`
}

func component(name string) bool {
	if !utf8.ValidString(name) || name == "" || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") || strings.ContainsAny(name, `/\:*?"<>|`) || strings.ContainsFunc(name, unicode.IsControl) {
		return false
	}
	stem, _, _ := strings.Cut(strings.ToUpper(name), ".")
	switch strings.TrimRight(stem, " ") {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$", "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9", "COM¹", "COM²", "COM³", "LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9", "LPT¹", "LPT²", "LPT³":
		return false
	}
	return true
}

func portablePath(name string) bool {
	for part := range strings.SplitSeq(name, "/") {
		if !component(part) || strings.EqualFold(part, ".git") {
			return false
		}
	}
	return true
}

func (b *Bundle) validate() error {
	if b.Version != version {
		return fmt.Errorf("unsupported sync bundle version %d", b.Version)
	}
	if len(b.Skills)+len(b.Profiles) == 0 {
		return fmt.Errorf("bundle has no selected skills or profiles")
	}
	skills := make(map[string]bool)
	categories := make(map[string]string)
	for i := range b.Skills {
		s := &b.Skills[i]
		if !component(s.Name) || !component(s.Category) || strings.Contains(s.Category, "..") || skills[s.Name] {
			return fmt.Errorf("invalid or duplicate skill %q in category %q", s.Name, s.Category)
		}
		if err := registry.ValidateSkillName(s.Name); err != nil {
			return err
		}
		folded := strings.ToLower(s.Category)
		if previous, ok := categories[folded]; ok && previous != s.Category {
			return fmt.Errorf("conflicting categories %q and %q", previous, s.Category)
		}
		categories[folded] = s.Category
		skills[s.Name] = true
		if err := s.validate(); err != nil {
			return fmt.Errorf("skill %q: %w", s.Name, err)
		}
	}
	profiles := make(map[string]bool)
	for _, p := range b.Profiles {
		key := strings.ToLower(p.Name)
		if !component(p.Name) || profiles[key] {
			return fmt.Errorf("invalid or duplicate profile %q", p.Name)
		}
		profiles[key] = true
		if err := p.Profile.ValidateMembers(func(name string) error {
			if !skills[name] {
				return fmt.Errorf("missing from bundle")
			}
			return nil
		}, func(name string) error {
			if !component(name) {
				return fmt.Errorf("invalid MCP name")
			}
			return nil
		}); err != nil {
			return fmt.Errorf("profile %q: %w", p.Name, err)
		}
	}
	return nil
}

func (s *Skill) validate() error {
	sort.Slice(s.Files, func(i, j int) bool { return s.Files[i].Path < s.Files[j].Path })
	entries := make(map[string]bool)
	folded := make(map[string]bool)
	hasSkill := false
	for _, entry := range s.Files {
		key := strings.ToLower(entry.Path)
		if !portablePath(entry.Path) || folded[key] || (entry.Dir && (entry.Executable || len(entry.Data) != 0)) {
			return fmt.Errorf("unsafe, invalid or duplicate entry %q", entry.Path)
		}
		if parent := path.Dir(entry.Path); parent != "." && !entries[parent] {
			return fmt.Errorf("entry %q requires directory %q", entry.Path, parent)
		}
		if key == registry.OriginFile {
			if entry.Path != registry.OriginFile || entry.Dir {
				return fmt.Errorf("invalid origin entry %q", entry.Path)
			}
			if _, err := portableOrigin(entry.Data, false); err != nil {
				return err
			}
		}
		entries[entry.Path] = entry.Dir
		folded[key] = true
		if entry.Path == "SKILL.md" && !entry.Dir {
			if declared := registry.DeclaredSkillName(entry.Data); declared != "" && declared != s.Name {
				return fmt.Errorf("SKILL.md declares %q, expected %q", declared, s.Name)
			}
			hasSkill = true
		}
	}
	if !hasSkill {
		return fmt.Errorf("missing regular SKILL.md")
	}
	return nil
}

// Keep portable provenance fields and replace local paths with a snapshot identifier.
func portableOrigin(data []byte, redact bool) ([]byte, error) {
	var origin registry.SkillOrigin
	if err := json.Unmarshal(data, &origin); err != nil {
		return nil, fmt.Errorf("invalid skill origin: %w", err)
	}
	if origin.SchemaVersion < 0 || origin.SchemaVersion > registry.MetadataSchemaVersion || origin.Source == "" {
		return nil, fmt.Errorf("invalid skill origin")
	}
	switch origin.SourceKind {
	case "", registry.SourceGit, registry.SourceWellKnown, registry.SourceLocalSnapshot:
	default:
		return nil, fmt.Errorf("unsupported origin source kind %q", origin.SourceKind)
	}
	u, err := url.Parse(origin.Source)
	remote := err == nil && u.Hostname() != "" && (u.Scheme == "https" || u.Scheme == "http" || u.Scheme == "ssh" || u.Scheme == "git")
	if !remote && registry.IsGitURL(origin.Source) {
		host, repo, ok := strings.Cut(origin.Source, ":")
		remote = ok && strings.HasPrefix(host, "git@") && component(strings.TrimPrefix(host, "git@")) && portablePath(repo)
	}
	if origin.SourceKind == registry.SourceLocalSnapshot || !remote {
		if !redact && (origin.SourceKind != registry.SourceLocalSnapshot || origin.Source != localSource) {
			return nil, fmt.Errorf("nonportable skill origin")
		}
		origin.SourceKind = registry.SourceLocalSnapshot
		origin.Source = localSource
	} else if u != nil && u.Host != "" && (u.User != nil && !(u.Scheme == "ssh" && u.User.String() == "git") || u.RawQuery != "" || u.Fragment != "") {
		return nil, fmt.Errorf("origin URL contains user information, a query or a fragment")
	}
	for _, subpath := range []string{origin.SubPath, origin.RelPath} {
		if subpath != "" && subpath != "." && !portablePath(subpath) {
			return nil, fmt.Errorf("unsafe origin subpath %q", subpath)
		}
	}
	return json.Marshal(origin)
}

func readRegular(root *os.Root, name string, budget *int) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%q is not a regular file", name)
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, int64(*budget)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > *budget {
		return nil, fmt.Errorf("sync bundle exceeds %d bytes", maxBundle)
	}
	*budget -= len(data)
	return data, nil
}

func snapshot(root *os.Root, name string, budget *int) ([]Entry, error) {
	var entries []Entry
	err := fs.WalkDir(root.FS(), name, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == name {
			if !d.IsDir() {
				return fmt.Errorf("%q is not a skill directory", p)
			}
			return nil
		}
		relative := strings.TrimPrefix(p, name+"/")
		if !portablePath(relative) {
			return fmt.Errorf("unsafe skill path %q", relative)
		}
		entry := Entry{Path: relative, Dir: d.IsDir()}
		if !entry.Dir {
			info, err := d.Info()
			if err != nil {
				return err
			}
			entry.Executable = info.Mode().Perm()&0111 != 0
			entry.Data, err = readRegular(root, p, budget)
			if err != nil {
				return err
			}
			if len(entry.Data) == 0 {
				entry.Data = nil
			}
			if relative == registry.OriginFile {
				entry.Data, err = portableOrigin(entry.Data, true)
				if err != nil {
					return err
				}
			}
		}
		entries = append(entries, entry)
		return nil
	})
	return entries, err
}

// Collect selects Registry skills, including each selected profile's skill dependencies.
func Collect(registryDir, profilesDir string, names, profiles []string) (*Bundle, error) {
	b := &Bundle{Version: version, Skills: []Skill{}, Profiles: []NamedProfile{}}
	budget := maxBundle
	selected := make(map[string]bool)
	for _, name := range names {
		selected[name] = true
	}
	if len(profiles) != 0 {
		root, err := openDirectory(profilesDir)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		seen := make(map[string]bool)
		for _, name := range profiles {
			if !component(name) {
				return nil, fmt.Errorf("unsafe profile name %q", name)
			}
			if seen[name] {
				continue
			}
			seen[name] = true
			data, err := readRegular(root, name+".json", &budget)
			if err != nil {
				return nil, fmt.Errorf("profile %q: %w", name, err)
			}
			p := NamedProfile{Name: name}
			if err := decode(data, &p.Profile); err != nil {
				return nil, fmt.Errorf("profile %q: %w", name, err)
			}
			b.Profiles = append(b.Profiles, p)
			for _, skill := range p.Profile.Skills {
				selected[skill] = true
			}
		}
	}
	if len(selected) != 0 {
		root, err := openDirectory(registryDir)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		if err := directory(root, "skills"); err != nil {
			return nil, err
		}
		reg := registry.New(registryDir)
		for name := range selected {
			if err := registry.ValidateSkillName(name); err != nil {
				return nil, err
			}
			res, err := reg.ResolveUniqueSkill(name)
			if err != nil {
				return nil, err
			}
			if !component(res.Category) {
				return nil, fmt.Errorf("unsafe category %q", res.Category)
			}
			category := "skills/" + res.Category
			if err := directory(root, category); err != nil {
				return nil, err
			}
			files, err := snapshot(root, category+"/"+name, &budget)
			if err != nil {
				return nil, err
			}
			b.Skills = append(b.Skills, Skill{Name: name, Category: res.Category, Files: files})
		}
	}
	sort.Slice(b.Skills, func(i, j int) bool { return b.Skills[i].Name < b.Skills[j].Name })
	sort.Slice(b.Profiles, func(i, j int) bool { return b.Profiles[i].Name < b.Profiles[j].Name })
	return b, b.validate()
}

func decode(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("unexpected trailing JSON")
	}
	return nil
}

func openDirectory(name string) (*os.Root, error) {
	info, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%q is not a directory", name)
	}
	return os.OpenRoot(name)
}

func directory(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%q is not a directory", name)
	}
	return nil
}

func Read(filename string) (*Bundle, error) {
	root, err := os.OpenRoot(filepath.Dir(filename))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	budget := maxBundle
	data, err := readRegular(root, filepath.Base(filename), &budget)
	if err != nil {
		return nil, err
	}
	var bundle Bundle
	if err := decode(data, &bundle); err != nil {
		return nil, err
	}
	return &bundle, bundle.validate()
}
