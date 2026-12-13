package drift

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/woyin/skills-manager/internal/lockfile"
	"github.com/woyin/skills-manager/internal/registry"
	"github.com/woyin/skills-manager/internal/tool"
)

func edgeMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func edgeWrite(t *testing.T, path, data string) {
	t.Helper()
	edgeMust(t, os.MkdirAll(filepath.Dir(path), 0755))
	edgeMust(t, os.WriteFile(path, []byte(data), 0644))
}

func edgeHistory(t *testing.T, path string) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite", path)
	edgeMust(t, err)
	t.Cleanup(func() { edgeMust(t, conn.Close()) })
	_, err = conn.Exec(`CREATE TABLE installations (id INTEGER PRIMARY KEY, project_path TEXT, profile TEXT, skills TEXT)`)
	edgeMust(t, err)
	return conn
}

func edgeExec(t *testing.T, conn *sql.DB, query string, args ...any) {
	t.Helper()
	_, err := conn.Exec(query, args...)
	edgeMust(t, err)
}

func edgeAddHistory(t *testing.T, conn *sql.DB, project string, profile any, paths ...string) {
	t.Helper()
	encoded, err := json.Marshal(paths)
	edgeMust(t, err)
	edgeExec(t, conn, `INSERT INTO installations (project_path, profile, skills) VALUES (?, ?, ?)`, project, profile, string(encoded))
}

func TestInspectHistoryLegacyPaths(t *testing.T) {
	cwd, err := os.Getwd()
	edgeMust(t, err)
	project := t.TempDir()
	rel, err := filepath.Rel(cwd, project)
	edgeMust(t, err)
	dbPath := filepath.Join(t.TempDir(), "history #1.db")
	conn := edgeHistory(t, dbPath)
	var mode string
	edgeMust(t, conn.QueryRow(`PRAGMA journal_mode=WAL`).Scan(&mode))
	if mode != "wal" {
		t.Fatalf("journal mode = %q, want wal", mode)
	}
	root := tool.GetProjectSkillDir(tool.Claude, project)
	arg := filepath.Join(t.TempDir(), "project-alias")
	edgeMust(t, os.Symlink(project, arg))
	absPath := filepath.Join(root, "absolute")
	argPath := filepath.Join(root, "argument")
	dotPath := filepath.Join(root, "dot-relative")
	relPath := filepath.Join(root, "relative")
	outside := filepath.Join(t.TempDir(), "outside")
	edgeAddHistory(t, conn, project, nil, absPath, outside, filepath.Join(root, "nested", "child"))
	edgeAddHistory(t, conn, arg, "", argPath, absPath)
	edgeAddHistory(t, conn, "./"+rel, "legacy", dotPath)
	edgeAddHistory(t, conn, rel, "legacy", relPath)
	edgeAddHistory(t, conn, project, "registry-install/global", filepath.Join(root, "global"))
	edgeAddHistory(t, conn, t.TempDir(), "legacy", filepath.Join(root, "wrong-project"))
	edgeExec(t, conn, `INSERT INTO installations (project_path, skills) VALUES (?, NULL)`, project)
	edgeWrite(t, filepath.Join(root, "unrecorded", "SKILL.md"), "unmanaged")

	check := func(t *testing.T) {
		t.Helper()
		report, err := Inspect(t.Context(), project, arg, dbPath, t.TempDir())
		edgeMust(t, err)
		var paths []string
		for _, skill := range report.Skills {
			if skill.Status != "missing" || skill.Baseline != "registry" {
				t.Errorf("unexpected history skill: %+v", skill)
			}
			paths = append(paths, skill.Path)
		}
		if want := []string{absPath, argPath, dotPath, relPath}; !reflect.DeepEqual(paths, want) {
			t.Errorf("paths = %q, want %q", paths, want)
		}
	}
	t.Run("active WAL", func(t *testing.T) {
		info, err := os.Stat(dbPath + "-wal")
		edgeMust(t, err)
		if info.Size() == 0 {
			t.Fatal("setup produced an empty WAL")
		}
		check(t)
	})
	edgeMust(t, conn.Close())
	t.Run("closed WAL without new sidecars", func(t *testing.T) {
		check(t)
		for _, suffix := range []string{"-wal", "-shm"} {
			if _, err := os.Stat(dbPath + suffix); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("stat %s: got %v, want missing sidecar", suffix, err)
			}
		}
	})
}

func TestInspectHistoryRemovalWatermark(t *testing.T) {
	project := t.TempDir()
	db := filepath.Join(t.TempDir(), "sm.db")
	conn := edgeHistory(t, db)
	a := filepath.Join(project, "a")
	b := filepath.Join(project, "b")
	edgeAddHistory(t, conn, project, nil, a, b)
	edgeExec(t, conn, `CREATE TABLE uninstalled_paths(path TEXT PRIMARY KEY, through_id INTEGER)`)
	edgeExec(t, conn, `INSERT INTO uninstalled_paths VALUES (?,1)`, a)
	paths, err := installationPaths(t.Context(), db, project, project)
	edgeMust(t, err)
	if !reflect.DeepEqual(paths, []string{b}) {
		t.Fatal(paths)
	}
	edgeAddHistory(t, conn, project, nil, a)
	paths, err = installationPaths(t.Context(), db, project, project)
	edgeMust(t, err)
	if len(paths) != 2 {
		t.Fatal(paths)
	}
}

func TestInspectHistoryErrors(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		setup      func(*testing.T, string, string)
	}{
		{"invalid skills JSON", "installation 42", func(t *testing.T, project, path string) {
			conn := edgeHistory(t, path)
			edgeExec(t, conn, `INSERT INTO installations VALUES (41, ?, NULL, '[]'), (42, ?, NULL, '{')`, project, project)
		}},
		{"missing installations table", "no such table: installations", func(t *testing.T, _, path string) {
			conn := edgeHistory(t, path)
			edgeExec(t, conn, `DROP TABLE installations`)
		}},
		{"not SQLite", "file is not a database", func(t *testing.T, _, path string) {
			edgeWrite(t, path, strings.Repeat("not a database\n", 100))
		}},
		{"WAL without shared memory", "without its shared-memory file", func(t *testing.T, _, path string) {
			live := filepath.Join(t.TempDir(), "live.db")
			conn := edgeHistory(t, live)
			edgeExec(t, conn, `PRAGMA journal_mode=WAL`)
			edgeAddHistory(t, conn, "demo", nil, "skill")
			for _, suffix := range []string{"", "-wal"} {
				data, err := os.ReadFile(live + suffix)
				edgeMust(t, err)
				edgeWrite(t, path+suffix, string(data))
			}
		}},
		{"database path loop", "reading installation history", func(t *testing.T, _, path string) {
			edgeMust(t, os.Symlink(filepath.Base(path), path))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := t.TempDir()
			path := filepath.Join(t.TempDir(), "history.db")
			tc.setup(t, project, path)
			report, err := Inspect(t.Context(), project, project, path, t.TempDir())
			if err == nil || !strings.Contains(err.Error(), "reading installation history") || !strings.Contains(err.Error(), tc.want) || len(report.Skills) != 0 {
				t.Fatalf("Inspect = %+v, %v, want history error containing %q", report, err, tc.want)
			}
			if tc.name == "database path loop" && !errors.Is(err, syscall.ELOOP) {
				t.Errorf("error = %v, want ELOOP", err)
			}
		})
	}
}

func TestInspectProjectInputErrors(t *testing.T) {
	for _, tc := range []struct{ name, file, data, want string }{
		{"project is a file", "", "", "project path is not a directory"},
		{"lock parse", "skills-lock.json", "{", "parsing skills-lock.json"},
		{"null lock entry", "skills-lock.json", `{"version":1,"skills":{"demo":null}}`, "null lock entry"},
		{"invalid locked name", "skills-lock.json", `{"version":1,"skills":{"../demo":{}}}`, "invalid locked skill name"},
		{"invalid Eve subagent", "skills-lock.json", `{"version":1,"skills":{"demo":{"subagents":["../eve"]}}}`, "invalid locked Eve subagent"},
		{"config parse", ".sm.json", "{", "unexpected end of JSON input"},
		{"unknown managed agent", ".sm.json", `{"curation":{"managed":{"unknown-agent":["demo"]}}}`, "unknown managed agent"},
		{"invalid managed name", ".sm.json", `{"curation":{"managed":{"claude":["nested/demo"]}}}`, "invalid managed skill name"},
		{"config read", ".sm.json", "", ".sm.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			project := root
			switch tc.name {
			case "project is a file":
				project = filepath.Join(root, "file")
				edgeWrite(t, project, "data")
			case "config read":
				edgeMust(t, os.Mkdir(filepath.Join(root, tc.file), 0755))
			default:
				edgeWrite(t, filepath.Join(root, tc.file), tc.data)
			}
			_, err := Inspect(t.Context(), project, project, filepath.Join(root, "absent.db"), root)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Inspect error = %v, want %q", err, tc.want)
			}
			if tc.name == "config read" && !errors.Is(err, syscall.EISDIR) {
				t.Errorf("error = %v, want EISDIR", err)
			}
		})
	}
}

func TestInspectLockHashAndOrigin(t *testing.T) {
	project := t.TempDir()
	root := tool.GetProjectSkillDir(tool.Claude, project)
	dest := filepath.Join(root, "demo")
	edgeWrite(t, filepath.Join(dest, "SKILL.md"), "original")
	edgeMust(t, os.Symlink("SKILL.md", filepath.Join(dest, "alias.md")))
	hash, err := lockfile.ComputeHash(dest)
	edgeMust(t, err)
	regDir := t.TempDir()
	origin := registry.SkillOrigin{Source: "https://example.com/installed", Ref: "installed-ref", Commit: "installed-commit"}
	edgeMust(t, registry.New(regDir).WriteOrigin(dest, origin))
	edgeMust(t, os.Mkdir(filepath.Join(dest, ".git"), 0755))
	edgeMust(t, os.Symlink("does-not-exist", filepath.Join(dest, ".git", "ignored")))
	manager := lockfile.NewManager(project)
	dbPath := filepath.Join(project, "absent.db")
	for _, tc := range []struct {
		name                    string
		entry                   lockfile.SkillEntry
		status, source, version string
	}{
		{"source hash excludes origin", lockfile.SkillEntry{ComputedHash: hash, SourceURL: "https://example.com/locked"}, "clean", "https://example.com/locked", origin.Ref},
		{"origin fills empty lock source", lockfile.SkillEntry{ComputedHash: hash, Ref: "locked-ref"}, "clean", origin.Source, "locked-ref"},
		{"missing expected hash", lockfile.SkillEntry{}, "unverifiable", origin.Source, origin.Ref},
		{"neither hash matches", lockfile.SkillEntry{ComputedHash: "old-hash"}, "modified", origin.Source, origin.Ref},
	} {
		t.Run(tc.name, func(t *testing.T) {
			edgeMust(t, manager.Upsert("demo", &tc.entry))
			report, err := Inspect(t.Context(), project, project, dbPath, regDir)
			edgeMust(t, err)
			if len(report.Skills) != 1 {
				t.Fatalf("unexpected report: %+v", report)
			}
			got := report.Skills[0]
			if got.Path != dest || got.Baseline != "lock" || got.Status != tc.status || got.Source != tc.source || got.Version != tc.version || got.Commit != origin.Commit || got.ExpectedHash != tc.entry.ComputedHash || got.ActualHash == "" {
				t.Fatalf("unexpected skill: %+v", got)
			}
			if tc.status == "clean" && got.ActualHash != hash {
				t.Errorf("actual hash = %q, want %q", got.ActualHash, hash)
			}
			if tc.entry.ComputedHash == "" && got.Detail != "lock entry has no expected hash" {
				t.Errorf("missing hash detail: %q", got.Detail)
			}
		})
	}
}

func TestInspectManagedRegistrySources(t *testing.T) {
	project, regDir := t.TempDir(), t.TempDir()
	root := tool.GetProjectSkillDir(tool.Claude, project)
	edgeWrite(t, filepath.Join(project, ".sm.json"), `{"curation":{"managed":{"claude":["unique","unique","conflict","absent","broken-original","plain"]}}}`)
	for _, name := range []string{"unique", "conflict", "absent", "broken-original", "plain", "unmanaged"} {
		edgeWrite(t, filepath.Join(root, name, "SKILL.md"), "content")
	}
	original := func(category, name string) string {
		t.Helper()
		dir := filepath.Join(regDir, "skills", category, name)
		edgeWrite(t, filepath.Join(dir, "SKILL.md"), "content")
		return dir
	}
	unique := original("global", "unique")
	origin := registry.SkillOrigin{Source: "https://example.com/registry", Ref: "v2", Commit: "abc123"}
	edgeMust(t, registry.New(regDir).WriteOrigin(unique, origin))
	edgeMust(t, os.RemoveAll(filepath.Join(root, "unique")))
	edgeMust(t, os.Symlink(unique, filepath.Join(root, "unique")))
	original("global", "conflict")
	original("codex-only", "conflict")
	broken := original("global", "broken-original")
	edgeMust(t, os.Symlink("missing", filepath.Join(broken, "asset")))
	plain := original("global", "plain")

	report, err := Inspect(t.Context(), project, project, filepath.Join(project, "absent.db"), regDir)
	edgeMust(t, err)
	want := []struct{ name, status, source, detail string }{
		{"absent", "unverifiable", "", "is not in the registry"},
		{"broken-original", "unverifiable", broken, "hashing Registry original"},
		{"conflict", "unverifiable", "", "exists in multiple categories"},
		{"plain", "clean", plain, ""},
		{"unique", "clean", origin.Source, ""},
	}
	if len(report.Skills) != len(want) || !report.HasIssues() {
		t.Fatalf("unexpected report: %+v", report)
	}
	for i, item := range want {
		got := report.Skills[i]
		if got.Name != item.name || got.Path != filepath.Join(root, item.name) || got.Status != item.status || got.Baseline != "registry" || got.Source != item.source || !strings.Contains(got.Detail, item.detail) || got.ActualHash == "" {
			t.Errorf("unexpected skill for %s: %+v", item.name, got)
		}
		if item.status == "clean" && got.ExpectedHash != got.ActualHash {
			t.Errorf("hash mismatch for %s: %+v", item.name, got)
		}
		if item.name == "unique" && (got.Version != origin.Ref || got.Commit != origin.Commit) {
			t.Errorf("origin metadata missing: %+v", got)
		}
	}
}

func TestInspectInstallationPathFailures(t *testing.T) {
	project := t.TempDir()
	root := tool.GetProjectSkillDir(tool.Claude, project)
	edgeMust(t, os.MkdirAll(root, 0755))
	edgeWrite(t, filepath.Join(root, "file"), "not a directory")
	edgeMust(t, os.Symlink("loop", filepath.Join(root, "loop")))
	edgeWrite(t, filepath.Join(root, "nested-link", "SKILL.md"), "content")
	edgeMust(t, os.Symlink("absent", filepath.Join(root, "nested-link", "asset")))
	edgeWrite(t, filepath.Join(root, "nested-loop", "SKILL.md"), "content")
	edgeMust(t, os.Symlink("asset", filepath.Join(root, "nested-loop", "asset")))
	edgeMust(t, os.MkdirAll(filepath.Join(root, "manifest-dir", "SKILL.md"), 0755))
	edgeMust(t, os.Mkdir(filepath.Join(root, "special"), 0755))
	edgeMust(t, syscall.Mkfifo(filepath.Join(root, "special", "pipe"), 0600))
	edgeMust(t, os.Symlink(strings.Repeat("x", 256), filepath.Join(root, "long-target")))
	edgeMust(t, lockfile.NewManager(project).UpsertMany(map[string]*lockfile.SkillEntry{
		"file": {}, "loop": {}, "nested-link": {}, "manifest-dir": {}, "special": {}, "long-target": {},
		"nested-loop": {}, "unlocated": {}, "eve": {Subagents: []string{"reviewer"}},
	}))
	report, err := Inspect(t.Context(), project, project, filepath.Join(project, "absent.db"), t.TempDir())
	edgeMust(t, err)
	want := []struct{ name, path, status, detail string }{
		{"eve", filepath.Join(project, "agent", "subagents", "reviewer", "skills", "eve"), "missing", "installation path does not exist"},
		{"file", filepath.Join(root, "file"), "unverifiable", "skill path is not a directory"},
		{"long-target", filepath.Join(root, "long-target"), "unverifiable", "file name too long"},
		{"loop", filepath.Join(root, "loop"), "broken_link", "loop"},
		{"manifest-dir", filepath.Join(root, "manifest-dir"), "missing", "missing regular SKILL.md"},
		{"nested-link", filepath.Join(root, "nested-link"), "broken_link", "asset"},
		{"nested-loop", filepath.Join(root, "nested-loop"), "broken_link", "asset"},
		{"special", filepath.Join(root, "special"), "unverifiable", "cannot hash non-regular skill entry"},
		{"unlocated", "", "missing", "no installation found"},
	}
	if len(report.Skills) != len(want) {
		t.Fatalf("unexpected report: %+v", report)
	}
	for i, item := range want {
		got := report.Skills[i]
		if got.Name != item.name || got.Path != item.path || got.Status != item.status || !strings.Contains(got.Detail, item.detail) {
			t.Errorf("unexpected skill for %s: %+v", item.name, got)
		}
	}
}
