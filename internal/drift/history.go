package drift

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// The normal database opener creates tables and changes pragmas. Use a read-only
// connection here, including when the WAL database has been cleanly closed.
func installationPaths(ctx context.Context, dbPath, projectDir, projectArg string) ([]string, error) {
	if _, err := os.Stat(dbPath); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, err
	}
	params := url.Values{"mode": {"ro"}}
	if _, err := os.Stat(abs + "-wal"); errors.Is(err, os.ErrNotExist) {
		// SQLite would otherwise create WAL sidecars just to read this database.
		params.Set("immutable", "1")
	} else if err != nil {
		return nil, err
	} else if _, err := os.Stat(abs + "-shm"); err != nil {
		return nil, fmt.Errorf("cannot read WAL database without its shared-memory file: %w", err)
	}
	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(abs), RawQuery: params.Encode()}
	conn, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	// Older databases have no uninstall markers. Keep inspection strictly read-only.
	removed := map[string]int64{}
	var hasMarkers bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='uninstalled_paths')`).Scan(&hasMarkers); err != nil {
		return nil, err
	}
	if hasMarkers {
		r, err := conn.QueryContext(ctx, `SELECT path,through_id FROM uninstalled_paths`)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		for r.Next() {
			var p string
			var id int64
			if err := r.Scan(&p, &id); err != nil {
				return nil, err
			}
			removed[p] = id
		}
		if err := r.Err(); err != nil {
			return nil, err
		}
	}

	// Legacy installs store --dir verbatim. A relative spelling is meaningful
	// only relative to the current working directory.
	rel, err := filepath.Rel(currentDir(), projectDir)
	if err != nil {
		rel = projectDir
	}
	rows, err := conn.QueryContext(ctx, `SELECT id, skills FROM installations
		WHERE project_path IN (?, ?, ?, ?) AND COALESCE(profile, '') != 'registry-install/global'`,
		projectDir, projectArg, rel, "./"+rel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var paths []string
	for rows.Next() {
		var id int64
		var encoded sql.NullString
		if err := rows.Scan(&id, &encoded); err != nil {
			return nil, err
		}
		if !encoded.Valid {
			continue
		}
		var installed []string
		if err := json.Unmarshal([]byte(encoded.String), &installed); err != nil {
			return nil, fmt.Errorf("installation %d: %w", id, err)
		}
		for _, path := range installed {
			abs, err := filepath.Abs(path)
			if err != nil {
				return nil, err
			}
			if id > removed[abs] {
				paths = append(paths, path)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if params.Has("immutable") {
		if _, err := os.Stat(abs + "-wal"); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("installation database changed during inspection")
		}
	}
	return paths, nil
}

func currentDir() string {
	dir, _ := os.Getwd()
	return dir
}
