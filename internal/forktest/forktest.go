// Package forktest provides throwaway Postgres databases for the fork's DB
// tests. Tests that need a database are skipped unless LISTMONK_TEST_DSN is
// set, e.g. "postgres://postgres@localhost:5432/postgres?sslmode=disable".
// Each call creates a new database with upstream's schema.sql applied and
// drops it when the test ends.
package forktest

import (
	"crypto/rand"
	"encoding/hex"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/forkmigrations"
	_ "github.com/lib/pq"
)

const envDSN = "LISTMONK_TEST_DSN"

// NewDB returns a fresh database with schema.sql applied, and the fork
// migrations too if migrate is true.
func NewDB(t *testing.T, migrate bool) *sqlx.DB {
	t.Helper()

	dsn := os.Getenv(envDSN)
	if dsn == "" {
		// Don't let CI go green without exercising the DB tests.
		if os.Getenv("CI") != "" {
			t.Fatalf("%s must be set in CI", envDSN)
		}
		t.Skipf("%s not set; skipping DB test", envDSN)
	}

	admin, err := sqlx.Connect("postgres", dsn)
	if err != nil {
		t.Fatalf("error connecting to %s: %v", envDSN, err)
	}
	t.Cleanup(func() { admin.Close() })

	name := "lmtest_" + randHex(t)
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatalf("error creating test database: %v", err)
	}

	db, err := sqlx.Connect("postgres", withDB(t, dsn, name))
	if err != nil {
		t.Fatalf("error connecting to test database: %v", err)
	}
	db = db.Unsafe()

	t.Cleanup(func() {
		db.Close()
		if _, err := admin.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)"); err != nil {
			t.Logf("error dropping test database %s: %v", name, err)
		}
	})

	ApplySchema(t, db)

	if migrate {
		if err := forkmigrations.Run(db, log.New(io.Discard, "", 0)); err != nil {
			t.Fatalf("error running fork migrations: %v", err)
		}
	}

	return db
}

// ApplySchema runs upstream's schema.sql, which drops and recreates
// upstream's tables (as --install does).
func ApplySchema(t *testing.T, db *sqlx.DB) {
	t.Helper()
	schema, err := os.ReadFile(filepath.Join(repoRoot(t), "schema.sql"))
	if err != nil {
		t.Fatalf("error reading schema.sql: %v", err)
	}
	if _, err := db.Exec(string(schema)); err != nil {
		t.Fatalf("error applying schema.sql: %v", err)
	}
}

func withDB(t *testing.T, dsn, name string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("%s must be a postgres:// URL: %v", envDSN, err)
	}
	u.Path = "/" + name
	return u.String()
}

func randHex(t *testing.T) string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// repoRoot returns the module root, two levels above this file.
func repoRoot(t *testing.T) string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate forktest source file")
	}
	return filepath.Join(filepath.Dir(file), "..", "..")
}

// MustExec runs SQL and fails the test on error.
func MustExec(t *testing.T, db *sqlx.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

// ListID creates a list in the given brand and returns its ID.
func ListID(t *testing.T, db *sqlx.DB, name string, brandID int) int {
	t.Helper()
	var id int
	if err := db.Get(&id, `INSERT INTO lists (uuid, name, type, brand_id)
		VALUES (GEN_RANDOM_UUID(), $1, 'private', $2) RETURNING id`, name, brandID); err != nil {
		t.Fatalf("error creating list: %v", err)
	}
	return id
}
