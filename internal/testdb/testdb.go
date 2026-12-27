// Package testdb gives tests a fresh database on every supported backend.
package testdb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"djinn/orm"
	"djinn/orm/postgres"
	"djinn/orm/sqlite"
)

// Each runs fn against SQLite and, when DJINN_TEST_POSTGRES holds a connection
// URL, against a temporary PostgreSQL database.
func Each(t *testing.T, fn func(t *testing.T, db *orm.DB)) {
	t.Run("sqlite", func(t *testing.T) { fn(t, SQLite(t)) })
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("DJINN_TEST_POSTGRES")
		if dsn == "" {
			t.Skip("DJINN_TEST_POSTGRES is not set")
		}
		admin, err := postgres.Open(dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer admin.Close()
		// A schema of its own isolates the test within the given database.
		schema := fmt.Sprintf("djinn_test_%d", time.Now().UnixNano())
		if _, err := admin.Exec(context.Background(), "CREATE SCHEMA "+schema); err != nil {
			t.Fatal(err)
		}
		db, err := postgres.Open(dsn + "&search_path=" + schema)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			db.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
			db.Close()
		})
		fn(t, db)
	})
}

// SQLite returns an empty database in a temporary file.
func SQLite(t *testing.T) *orm.DB {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
