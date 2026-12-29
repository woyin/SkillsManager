package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitDB(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")

	database, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer database.Close()

	var tableCount int
	err = database.db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('installations','projects')").Scan(&tableCount)
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if tableCount != 2 {
		t.Errorf("Expected 2 tables, got %d", tableCount)
	}
}

func TestOpenCreatesParentDirectory(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "missing", "nested", "test.db")

	database, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer database.Close()

	if _, err := database.db.Exec("SELECT 1"); err != nil {
		t.Fatalf("Database is not usable: %v", err)
	}
}

func TestRecordInstallation(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")

	database, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer database.Close()

	err = database.RecordInstallation("/Users/test/project", "cloudflare", []string{"skill-a", "skill-b"}, []string{"mcp-x"})
	if err != nil {
		t.Fatalf("RecordInstallation failed: %v", err)
	}

	installs, err := database.GetInstallations("/Users/test/project")
	if err != nil {
		t.Fatalf("GetInstallations failed: %v", err)
	}
	if len(installs) != 1 {
		t.Fatalf("Expected 1 installation, got %d", len(installs))
	}
	if installs[0].Profile != "cloudflare" {
		t.Errorf("Expected profile 'cloudflare', got '%s'", installs[0].Profile)
	}
}

func TestUpsertProject(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")

	database, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer database.Close()

	err = database.UpsertProject("/Users/test/project", "cloudflare", []string{"extra-skill"}, []string{})
	if err != nil {
		t.Fatalf("UpsertProject failed: %v", err)
	}

	projects, err := database.GetAllProjects()
	if err != nil {
		t.Fatalf("GetAllProjects failed: %v", err)
	}
	if len(projects) != 1 {
		t.Fatalf("Expected 1 project, got %d", len(projects))
	}
	if projects[0].Profile != "cloudflare" {
		t.Errorf("Expected profile 'cloudflare', got '%s'", projects[0].Profile)
	}
}

func TestJSONFieldsMatchWebAPIContract(t *testing.T) {
	project := Project{
		Path:        "/Users/test/project",
		Profile:     "cloudflare",
		ExtraSkills: []string{"extra-skill"},
		ExtraMCP:    []string{"extra-mcp"},
	}
	projectJSON, err := json.Marshal(project)
	if err != nil {
		t.Fatalf("Marshal project failed: %v", err)
	}
	projectText := string(projectJSON)
	for _, field := range []string{"path", "profile", "extra_skills", "extra_mcp", "last_installed"} {
		if !strings.Contains(projectText, `"`+field+`"`) {
			t.Fatalf("Project JSON missing field %q: %s", field, projectText)
		}
	}
	if strings.Contains(projectText, "ExtraSkills") || strings.Contains(projectText, "ExtraMCP") {
		t.Fatalf("Project JSON exposed Go field names: %s", projectText)
	}

	installation := Installation{
		ProjectPath: "/Users/test/project",
		Profile:     "cloudflare",
		Skills:      []string{"skill-a"},
		MCP:         []string{"mcp-a"},
	}
	installationJSON, err := json.Marshal(installation)
	if err != nil {
		t.Fatalf("Marshal installation failed: %v", err)
	}
	installationText := string(installationJSON)
	for _, field := range []string{"id", "project_path", "profile", "skills", "mcp", "installed_at"} {
		if !strings.Contains(installationText, `"`+field+`"`) {
			t.Fatalf("Installation JSON missing field %q: %s", field, installationText)
		}
	}
	if strings.Contains(installationText, "ProjectPath") || strings.Contains(installationText, "InstalledAt") {
		t.Fatalf("Installation JSON exposed Go field names: %s", installationText)
	}
}

func TestGetAllInstallations(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")

	database, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer database.Close()

	// Record multiple installations across projects
	database.RecordInstallation("/project/a", "cloudflare", []string{"skill-1"}, []string{"mcp-1"})
	database.RecordInstallation("/project/b", "default", []string{"skill-2"}, []string{})

	installs, err := database.GetAllInstallations()
	if err != nil {
		t.Fatalf("GetAllInstallations failed: %v", err)
	}
	if len(installs) != 2 {
		t.Fatalf("Expected 2 installations, got %d", len(installs))
	}
}

func TestGetAllInstallationsEmpty(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")

	database, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer database.Close()

	installs, err := database.GetAllInstallations()
	if err != nil {
		t.Fatalf("GetAllInstallations failed: %v", err)
	}
	if len(installs) != 0 {
		t.Errorf("Expected 0 installations, got %d", len(installs))
	}
}

func TestRemoveProject(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")

	database, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer database.Close()

	database.UpsertProject("/project/a", "cloudflare", []string{"skill-1"}, []string{})
	database.UpsertProject("/project/b", "default", []string{}, []string{})

	if err := database.RemoveProject("/project/a"); err != nil {
		t.Fatalf("RemoveProject failed: %v", err)
	}

	projects, err := database.GetAllProjects()
	if err != nil {
		t.Fatalf("GetAllProjects failed: %v", err)
	}
	if len(projects) != 1 {
		t.Fatalf("Expected 1 project after removal, got %d", len(projects))
	}
	if projects[0].Path != "/project/b" {
		t.Errorf("Expected remaining project to be /project/b, got %s", projects[0].Path)
	}
}

func TestRemoveProjectNonExistent(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")

	database, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer database.Close()

	// Should not error — DELETE with no match is fine
	if err := database.RemoveProject("/nonexistent"); err != nil {
		t.Fatalf("RemoveProject should not error for nonexistent path: %v", err)
	}
}

func TestUpsertProjectUpdate(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")

	database, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer database.Close()

	database.UpsertProject("/project/a", "old-profile", []string{"old-skill"}, []string{})
	database.UpsertProject("/project/a", "new-profile", []string{"new-skill"}, []string{"mcp-new"})

	projects, err := database.GetAllProjects()
	if err != nil {
		t.Fatalf("GetAllProjects failed: %v", err)
	}
	if len(projects) != 1 {
		t.Fatalf("Expected 1 project (upsert), got %d", len(projects))
	}
	if projects[0].Profile != "new-profile" {
		t.Errorf("Expected profile 'new-profile', got '%s'", projects[0].Profile)
	}
}

func TestClose(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")

	database, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	if err := database.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
}


func TestSchemaIndexesExist(t *testing.T) {
	dir := t.TempDir()
	database, err := Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer database.Close()

	want := map[string]string{
		"idx_installations_project_time": "project_path,installed_at",
		"idx_installations_time":         "installed_at",
	}
	for name, wantCols := range want {
		var found int
		if err := database.db.QueryRow(
			"SELECT count(*) FROM sqlite_master WHERE type='index' AND name=?", name,
		).Scan(&found); err != nil {
			t.Fatalf("query index %s failed: %v", name, err)
		}
		if found != 1 {
			t.Fatalf("expected index %s to exist, found=%d", name, found)
		}

		rows, err := database.db.Query("PRAGMA index_info(" + name + ")")
		if err != nil {
			t.Fatalf("index_info(%s) failed: %v", name, err)
		}
		var cols []string
		for rows.Next() {
			var seqno, cid int
			var colName string
			if err := rows.Scan(&seqno, &cid, &colName); err != nil {
				rows.Close()
				t.Fatalf("scan index_info(%s) failed: %v", name, err)
			}
			cols = append(cols, colName)
		}
		rows.Close()
		if got := strings.Join(cols, ","); got != wantCols {
			t.Errorf("index %s columns = %q, want %q", name, got, wantCols)
		}
	}
}

func TestPragmasApplyAcrossPooledConnections(t *testing.T) {
	dir := t.TempDir()
	database, err := Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer database.Close()

	if got := database.db.Stats().MaxOpenConnections; got != 4 {
		t.Fatalf("MaxOpenConnections = %d, want 4", got)
	}

	ctx := context.Background()
	conns := make([]*sql.Conn, 0, 4)
	for i := 0; i < 4; i++ {
		c, err := database.db.Conn(ctx)
		if err != nil {
			t.Fatalf("acquire conn %d failed: %v", i, err)
		}
		conns = append(conns, c)
	}
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()

	for i, c := range conns {
		var journalMode string
		if err := c.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
			t.Fatalf("conn %d journal_mode query failed: %v", i, err)
		}
		if strings.ToLower(journalMode) != "wal" {
			t.Errorf("conn %d journal_mode = %q, want wal", i, journalMode)
		}

		checks := []struct {
			pragma string
			want   int
		}{
			{"PRAGMA synchronous", 1},     // NORMAL
			{"PRAGMA busy_timeout", 5000}, // 5000ms
			{"PRAGMA foreign_keys", 1},    // ON
			{"PRAGMA temp_store", 2},      // MEMORY
			{"PRAGMA cache_size", -8000},
		}
		for _, ck := range checks {
			var got int
			if err := c.QueryRowContext(ctx, ck.pragma).Scan(&got); err != nil {
				t.Fatalf("conn %d %s query failed: %v", i, ck.pragma, err)
			}
			if got != ck.want {
				t.Errorf("conn %d %s = %d, want %d", i, ck.pragma, got, ck.want)
			}
		}
	}
}

func TestOpenSpecialCharacterPaths(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"with space.db", "hash#q?x.db"} {
		dbPath := filepath.Join(dir, name)
		database, err := Open(dbPath)
		if err != nil {
			t.Fatalf("Open(%q) failed: %v", name, err)
		}
		if err := database.RecordInstallation("/project/x", "default", []string{"s"}, []string{}); err != nil {
			t.Fatalf("RecordInstallation(%q) failed: %v", name, err)
		}
		installs, err := database.GetInstallations("/project/x")
		if err != nil || len(installs) != 1 {
			t.Fatalf("GetInstallations(%q) = %d, %v", name, len(installs), err)
		}
		database.Close()
	}
}

func TestOpenInMemory(t *testing.T) {
	database, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open(:memory:) failed: %v", err)
	}
	defer database.Close()
	if err := database.RecordInstallation("/project/mem", "default", []string{"s"}, []string{}); err != nil {
		t.Fatalf("RecordInstallation failed: %v", err)
	}
	installs, err := database.GetInstallations("/project/mem")
	if err != nil || len(installs) != 1 {
		t.Fatalf("GetInstallations = %d, %v", len(installs), err)
	}
}

func seedLargeInstallations(tb testing.TB, database *DB, rows, projects int) {
	tb.Helper()
	tx, err := database.db.Begin()
	if err != nil {
		tb.Fatalf("begin tx failed: %v", err)
	}
	stmt, err := tx.Prepare("INSERT INTO installations (project_path, profile, skills, mcp) VALUES (?, ?, ?, ?)")
	if err != nil {
		tx.Rollback()
		tb.Fatalf("prepare failed: %v", err)
	}
	for i := 0; i < rows; i++ {
		project := fmt.Sprintf("/project/%d", i%projects)
		if _, err := stmt.Exec(project, "default", "[\"skill-a\",\"skill-b\"]", "[\"mcp-x\"]"); err != nil {
			stmt.Close()
			tx.Rollback()
			tb.Fatalf("seed row %d failed: %v", i, err)
		}
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		tb.Fatalf("commit seed failed: %v", err)
	}
}

func TestGetRecentInstallations(t *testing.T) {
	dir := t.TempDir()
	database, err := Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer database.Close()

	// 显式写入不同时间戳，避免同秒 CURRENT_TIMESTAMP 导致排序不确定。
	for i, ts := range []string{"2024-01-01 00:00:00", "2024-01-02 00:00:00", "2024-01-03 00:00:00"} {
		if _, err := database.db.Exec(
			"INSERT INTO installations (project_path, profile, skills, mcp, installed_at) VALUES (?, ?, ?, ?, ?)",
			fmt.Sprintf("/project/%d", i), "default", "[]", "[]", ts,
		); err != nil {
			t.Fatalf("insert row %d failed: %v", i, err)
		}
	}

	recent, err := database.GetRecentInstallations(2)
	if err != nil {
		t.Fatalf("GetRecentInstallations failed: %v", err)
	}
	if len(recent) != 2 {
		t.Fatalf("Expected 2 installations, got %d", len(recent))
	}
	if recent[0].ProjectPath != "/project/2" || recent[1].ProjectPath != "/project/1" {
		t.Fatalf("Expected newest first [/project/2 /project/1], got [%s %s]", recent[0].ProjectPath, recent[1].ProjectPath)
	}

	// limit 大于总数时返回全部。
	all, err := database.GetRecentInstallations(10)
	if err != nil {
		t.Fatalf("GetRecentInstallations(10) failed: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("Expected 3 installations, got %d", len(all))
	}

	// GetAllInstallations 签名与行为保持不变。
	full, err := database.GetAllInstallations()
	if err != nil || len(full) != 3 {
		t.Fatalf("GetAllInstallations = %d, %v", len(full), err)
	}
}

func BenchmarkGetInstallationsLarge(b *testing.B) {
	dir := b.TempDir()
	database, err := Open(filepath.Join(dir, "bench.db"))
	if err != nil {
		b.Fatalf("Open failed: %v", err)
	}
	defer database.Close()

	const (
		totalRows = 5000
		projects  = 50
	)
	seedLargeInstallations(b, database, totalRows, projects)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		installs, err := database.GetInstallations(fmt.Sprintf("/project/%d", i%projects))
		if err != nil {
			b.Fatalf("GetInstallations failed: %v", err)
		}
		if len(installs) != totalRows/projects {
			b.Fatalf("got %d installations, want %d", len(installs), totalRows/projects)
		}
	}
}
