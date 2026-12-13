package portable

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/woyin/skills-manager/internal/registry"
)

func edgeMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func edgeError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want an error containing %q", err, want)
	}
}

func edgeWrite(t *testing.T, path, content string, mode fs.FileMode) {
	t.Helper()
	edgeMust(t, os.MkdirAll(filepath.Dir(path), 0700))
	edgeMust(t, os.WriteFile(path, []byte(content), mode))
}

func edgeRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	edgeMust(t, err)
	return data
}

func edgeAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Lstat(%q) = %v, want absent", path, err)
	}
}

func TestPortableOriginMigration(t *testing.T) {
	for _, tt := range []struct {
		name, source, kind, wantSource, wantKind, err string
	}{
		{name: "legacy local", source: "/private/work/migration-source", wantSource: "local-snapshot", wantKind: "local-snapshot"},
		{name: "explicit snapshot", source: "https://example.com/private/repo", kind: "local-snapshot", wantSource: "local-snapshot", wantKind: "local-snapshot"},
		{name: "public HTTPS", source: "https://example.com/team/repo.git", kind: "git", wantSource: "https://example.com/team/repo.git", wantKind: "git"},
		{name: "git SSH", source: "ssh://git@example.com/team/repo.git", kind: "git", wantSource: "ssh://git@example.com/team/repo.git", wantKind: "git"},
		{name: "SCP syntax", source: "git@example.com:team/repo.git", kind: "git", wantSource: "git@example.com:team/repo.git", wantKind: "git"},
		{name: "credential", source: "https://user:fixture-secret@example.com/repo", kind: "git", err: "origin URL contains"},
		{name: "query", source: "https://example.com/repo?token=fixture-secret", kind: "git", err: "origin URL contains"},
		{name: "fragment", source: "https://example.com/repo#fixture-secret", kind: "git", err: "origin URL contains"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reg := t.TempDir()
			skill := filepath.Join(reg, "skills/global/demo")
			edgeWrite(t, filepath.Join(skill, "SKILL.md"), "demo", 0600)
			original := registry.SkillOrigin{Source: tt.source, SourceKind: registry.SourceKind(tt.kind), Ref: "v1", SubPath: "nested/demo", RelPath: ".", Commit: "abc123"}
			data, err := json.Marshal(original)
			edgeMust(t, err)
			originPath := filepath.Join(skill, registry.OriginFile)
			edgeWrite(t, originPath, string(data), 0600)

			bundle, err := Collect(reg, "", []string{"demo"}, nil)
			if tt.err != "" {
				edgeError(t, err, tt.err)
				if strings.Contains(err.Error(), "fixture-secret") {
					t.Fatal("rejection leaked the source secret")
				}
				return
			}
			edgeMust(t, err)
			file := filepath.Join(t.TempDir(), "bundle.json")
			edgeMust(t, bundle.Write(file))
			bundle, err = Read(file)
			edgeMust(t, err)
			dest := t.TempDir()
			_, err = bundle.Import(dest, "", true)
			edgeMust(t, err)
			imported := edgeRead(t, filepath.Join(dest, "skills/global/demo", registry.OriginFile))
			if tt.source != tt.wantSource && bytes.Contains(imported, []byte(tt.source)) {
				t.Fatal("imported provenance retained the original source")
			}
			var got registry.SkillOrigin
			edgeMust(t, json.Unmarshal(imported, &got))
			want := original
			want.Source, want.SourceKind = tt.wantSource, registry.SourceKind(tt.wantKind)
			if got != want {
				t.Fatalf("imported origin = %+v, want %+v", got, want)
			}
			if !bytes.Equal(edgeRead(t, originPath), data) {
				t.Fatal("migration changed the source origin file")
			}
		})
	}
}

func TestPortableReadRejectsInvalidBundles(t *testing.T) {
	for _, tt := range []struct{ name, input, want string }{
		{"malformed JSON", `{"version":`, "unexpected EOF"},
		{"unknown field", `{"version":1,"extra":true}`, "unknown field"},
		{"trailing JSON", `{"version":1} {}`, "unexpected trailing JSON"},
		{"unsupported version", `{"version":2}`, "unsupported sync bundle version"},
		{"empty selection", `{"version":1}`, "no selected skills or profiles"},
		{"missing profile dependency", `{"version":1,"profiles":[{"name":"team","profile":{"skills":["demo"]}}]}`, "missing from bundle"},
		{"case-folded profiles", `{"version":1,"profiles":[{"name":"Team","profile":{}},{"name":"team","profile":{}}]}`, "duplicate profile"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "bundle.json")
			edgeWrite(t, file, tt.input, 0600)
			_, err := Read(file)
			edgeError(t, err, tt.want)
		})
	}
}

func TestPortableImportRejectsInvalidEntries(t *testing.T) {
	for _, tt := range []struct {
		name    string
		entries []Entry
		want    string
	}{
		{"absolute", []Entry{{Path: "/root"}}, "unsafe, invalid or duplicate entry"},
		{"traversal", []Entry{{Path: "../outside"}}, "unsafe, invalid or duplicate entry"},
		{"backslash", []Entry{{Path: "dir\\file"}}, "unsafe, invalid or duplicate entry"},
		{"empty component", []Entry{{Path: "dir//file"}}, "unsafe, invalid or duplicate entry"},
		{"reserved device", []Entry{{Path: "NUL.txt"}}, "unsafe, invalid or duplicate entry"},
		{"Git metadata", []Entry{{Path: ".GiT", Dir: true}}, "unsafe, invalid or duplicate entry"},
		{"case collision", []Entry{{Path: "Readme"}, {Path: "README"}}, "unsafe, invalid or duplicate entry"},
		{"directory with bytes", []Entry{{Path: "dir", Dir: true, Data: []byte("data")}}, "unsafe, invalid or duplicate entry"},
		{"missing parent", []Entry{{Path: "dir/child"}}, "requires directory"},
		{"file parent", []Entry{{Path: "dir"}, {Path: "dir/child"}}, "requires directory"},
		{"local provenance", []Entry{{Path: registry.OriginFile, Data: []byte(`{"source":"/private/legacy"}`)}}, "nonportable skill origin"},
		{"invalid origin path", []Entry{{Path: registry.OriginFile, Data: []byte(`{"source":"https://example.com/repo","sub_path":"../other"}`)}}, "unsafe origin subpath"},
		{"wrong origin casing", []Entry{{Path: strings.ToUpper(registry.OriginFile)}}, "invalid origin entry"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bundle := Bundle{Version: 1, Skills: []Skill{{Name: "demo", Category: "global", Files: append([]Entry{{Path: "SKILL.md"}}, tt.entries...)}}}
			reg := filepath.Join(t.TempDir(), "registry")
			changes, err := bundle.Import(reg, "", true)
			edgeError(t, err, tt.want)
			if len(changes) != 0 {
				t.Fatalf("invalid import returned changes: %v", changes)
			}
			edgeAbsent(t, reg)
		})
	}
}

func TestPortableCollectAndReadRejectLinks(t *testing.T) {
	root := t.TempDir()
	reg := filepath.Join(root, "registry")
	skill := filepath.Join(reg, "skills/global/demo")
	edgeWrite(t, filepath.Join(skill, "SKILL.md"), "demo", 0600)
	outside := filepath.Join(root, "profile.json")
	edgeWrite(t, outside, `{"skills":["demo"]}`, 0600)

	link := filepath.Join(root, "linked.json")
	edgeMust(t, os.Symlink(outside, link))
	_, err := Read(link)
	edgeError(t, err, "not a regular file")
	_, err = Collect(reg, root, nil, []string{"linked"})
	edgeError(t, err, "not a regular file")

	edgeMust(t, os.Symlink("SKILL.md", filepath.Join(skill, "alias")))
	_, err = Collect(reg, "", []string{"demo"}, nil)
	edgeError(t, err, "not a regular file")
}

func TestPortableImportPreviewAndRepeat(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	skill := filepath.Join(source, "skills/global/demo")
	edgeWrite(t, filepath.Join(skill, "SKILL.md"), "demo", 0600)
	edgeWrite(t, filepath.Join(skill, "scripts/run"), "run", 0700)
	edgeWrite(t, filepath.Join(skill, "empty"), "", 0600)
	edgeMust(t, os.Mkdir(filepath.Join(skill, "vacant"), 0700))
	originalProfile := filepath.Join(root, "profiles", "team.json")
	edgeWrite(t, originalProfile, `{"skills":["demo"]}`, 0600)
	bundle, err := Collect(source, filepath.Dir(originalProfile), nil, []string{"team", "team"})
	edgeMust(t, err)
	file := filepath.Join(root, "bundle.json")
	edgeMust(t, bundle.Write(file))
	before := edgeRead(t, file)
	if err := bundle.Write(file); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second Write = %v, want file exists", err)
	}
	if !bytes.Equal(before, edgeRead(t, file)) {
		t.Fatal("second Write changed the existing bundle")
	}
	bundle, err = Read(file)
	edgeMust(t, err)

	reg, profiles := filepath.Join(root, "import-registry"), filepath.Join(root, "import-profiles")
	dest, profileDest := filepath.Join(reg, "skills/global/demo"), filepath.Join(profiles, "team.json")
	want := []Change{{Path: dest, Action: "add"}, {Path: profileDest, Action: "add"}}
	changes, err := bundle.Import(reg, profiles, false)
	edgeMust(t, err)
	if !reflect.DeepEqual(changes, want) {
		t.Fatalf("preview = %+v, want %+v", changes, want)
	}
	edgeAbsent(t, reg)
	edgeAbsent(t, profiles)
	changes, err = bundle.Import(reg, profiles, true)
	edgeMust(t, err)
	if !reflect.DeepEqual(changes, want) {
		t.Fatalf("apply = %+v, want %+v", changes, want)
	}
	runner := filepath.Join(dest, "scripts/run")
	info, err := os.Stat(runner)
	edgeMust(t, err)
	if info.Mode().Perm()&0100 == 0 || string(edgeRead(t, runner)) != "run" {
		t.Fatal("import did not preserve executable content and permission")
	}
	info, err = os.Stat(filepath.Join(dest, "vacant"))
	edgeMust(t, err)
	if !info.IsDir() || len(edgeRead(t, filepath.Join(dest, "empty"))) != 0 {
		t.Fatal("import did not preserve the empty directory and file")
	}
	var imported NamedProfile
	edgeMust(t, json.Unmarshal(edgeRead(t, profileDest), &imported.Profile))
	if !reflect.DeepEqual(imported.Profile.Skills, []string{"demo"}) {
		t.Fatalf("imported profile skills = %v", imported.Profile.Skills)
	}

	want[0].Action, want[1].Action = "keep", "keep"
	for _, apply := range []bool{false, true} {
		changes, err = bundle.Import(reg, profiles, apply)
		edgeMust(t, err)
		if !reflect.DeepEqual(changes, want) {
			t.Fatalf("repeated import (apply=%t) = %+v, want %+v", apply, changes, want)
		}
	}
}

func TestPortableImportConflictsAreFoundBeforeWrites(t *testing.T) {
	for _, tt := range []struct {
		name, want string
	}{
		{"other category", "already exists under other"},
		{"different profile", "different profile already exists"},
		{"linked profile", "invalid profile"},
		{"linked category", "expected directory"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			reg, profiles := filepath.Join(root, "registry"), filepath.Join(root, "profiles")
			dest := filepath.Join(reg, "skills/global/demo")
			bundle := Bundle{Version: 1, Skills: []Skill{{Name: "demo", Category: "global", Files: []Entry{{Path: "SKILL.md"}}}}, Profiles: []NamedProfile{{Name: "team"}}}
			var existing string
			content := "unchanged"
			switch tt.name {
			case "other category":
				existing = filepath.Join(reg, "skills/other/demo/SKILL.md")
			case "different profile":
				existing = filepath.Join(profiles, "team.json")
				content = `{"skills":["demo"]}`
			case "linked profile":
				existing = filepath.Join(root, "external.json")
				edgeMust(t, os.Mkdir(profiles, 0700))
				edgeMust(t, os.Symlink(existing, filepath.Join(profiles, "team.json")))
			case "linked category":
				existing = filepath.Join(root, "external", "preserve")
				edgeMust(t, os.MkdirAll(filepath.Join(reg, "skills"), 0700))
				edgeMust(t, os.Symlink(filepath.Dir(existing), filepath.Dir(dest)))
			}
			edgeWrite(t, existing, content, 0600)
			for _, apply := range []bool{false, true} {
				changes, err := bundle.Import(reg, profiles, apply)
				edgeError(t, err, tt.want)
				if len(changes) != 0 {
					t.Fatalf("conflicting import returned changes: %v", changes)
				}
				edgeAbsent(t, dest)
				if got := string(edgeRead(t, existing)); got != content {
					t.Fatalf("existing content changed to %q", got)
				}
			}
		})
	}
}
