package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

var errIntegrity = errors.New("sqlite integrity check failed")

// Never replace a live database just because it is busy, locked, or unreadable.
func corruptDatabase(err error) bool {
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Code() & 0xff {
	case sqlite3.SQLITE_NOTADB, sqlite3.SQLITE_CORRUPT:
		return true
	}
	return false
}

func databaseURI(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	u := url.URL{Scheme: "file", Path: abs}
	return u.String(), nil
}

// SQLite reads committed WAL pages and commits the destination in one transaction.
func copyDatabase(src, dst string) error {
	from, err := databaseURI(src)
	if err != nil {
		return err
	}
	to, err := databaseURI(dst)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", from+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	c, err := db.Conn(context.Background())
	if err != nil {
		return err
	}
	defer c.Close()
	var result string
	if err = c.QueryRowContext(context.Background(), "PRAGMA quick_check").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("%w: %s", errIntegrity, result)
	}
	return c.Raw(func(raw any) error {
		driver, ok := raw.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("sqlite online backup unavailable")
		}
		b, err := driver.NewBackup(to)
		if err != nil {
			return err
		}
		more, err := b.Step(-1)
		if more && err == nil {
			err = errors.New("incomplete sqlite backup")
		}
		return errors.Join(err, b.Finish())
	})
}
