package postgres

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/torikh42/treean/internal/platform/config"
	"github.com/torikh42/treean/migrations"
)

type failingDirFS struct {
	err error
}

func (f failingDirFS) Open(string) (fs.File, error) {
	return nil, f.err
}

func (f failingDirFS) ReadDir(string) ([]fs.DirEntry, error) {
	return nil, f.err
}

func TestCollectMigrationFiles(t *testing.T) {
	t.Parallel()

	t.Run("sorts sql files lexically and skips non-sql entries and dirs", func(t *testing.T) {
		t.Parallel()

		fsys := fstest.MapFS{
			"003_indexes.sql":       {Data: []byte("SELECT 3;")},
			"001_init.sql":          {Data: []byte("SELECT 1;")},
			"002_seed.sql":          {Data: []byte("SELECT 2;")},
			"embed.go":              {Data: []byte("package migrations")},
			"README.md":             {Data: []byte("# docs")},
			"004_notes.sql.bak":     {Data: []byte("backup")},
			"nested/999_ignore.sql": {Data: []byte("SELECT 999;")},
		}

		got, err := collectMigrationFiles(fsys)
		if err != nil {
			t.Fatalf("collectMigrationFiles() error = %v", err)
		}

		want := []string{"001_init.sql", "002_seed.sql", "003_indexes.sql"}
		if !slices.Equal(got, want) {
			t.Fatalf("collectMigrationFiles() = %v, want %v", got, want)
		}
	})

	t.Run("empty fs returns empty slice", func(t *testing.T) {
		t.Parallel()

		got, err := collectMigrationFiles(fstest.MapFS{})
		if err != nil {
			t.Fatalf("collectMigrationFiles() error = %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("collectMigrationFiles() = %v, want empty", got)
		}
	})

	t.Run("embedded migrations fs lists ordered sql files", func(t *testing.T) {
		t.Parallel()

		got, err := collectMigrationFiles(migrations.Files)
		if err != nil {
			t.Fatalf("collectMigrationFiles(migrations.Files) error = %v", err)
		}

		want := []string{"001_init_schema.sql", "002_seed_demo.sql", "003_order_idempotency.sql"}
		if !slices.Equal(got, want) {
			t.Fatalf("collectMigrationFiles(migrations.Files) = %v, want %v", got, want)
		}
	})

	t.Run("nil fs returns error", func(t *testing.T) {
		t.Parallel()

		if _, err := collectMigrationFiles(nil); err == nil {
			t.Fatal("expected error for nil filesystem")
		}
	})

	t.Run("propagates readdir error", func(t *testing.T) {
		t.Parallel()

		boom := errors.New("read dir failure")
		_, err := collectMigrationFiles(failingDirFS{err: boom})
		if !errors.Is(err, boom) {
			t.Fatalf("collectMigrationFiles() error = %v, want errors.Is(_, %v)", err, boom)
		}
	})
}

func TestPoolAndMigrationsGuards(t *testing.T) {
	t.Parallel()

	//nolint:staticcheck // SA1012 intentionally exercises nil context guard.
	if _, err := NewPool(nil, config.Config{}); err == nil {
		t.Fatal("expected error when NewPool context is nil")
	}
	if _, err := NewPool(context.Background(), config.Config{DatabaseURL: ""}); err == nil {
		t.Fatal("expected error when DatabaseURL is empty")
	}
	if _, err := buildPoolConfig(config.Config{
		DatabaseURL: "postgres://u:supersecret@localhost:5432/db",
		DBMaxConns:  5,
		DBMinConns:  10,
	}); err == nil {
		t.Fatal("expected error when DBMinConns > DBMaxConns")
	}

	sanitized := sanitizePoolError("dial", errors.New("failed for supersecret"), "supersecret")
	if strings.Contains(sanitized.Error(), "supersecret") {
		t.Fatalf("sanitizePoolError leaked password: %v", sanitized)
	}

	//nolint:staticcheck // SA1012 intentionally exercises nil context guard.
	if err := ApplyMigrations(nil, nil); err == nil {
		t.Fatal("expected error when ApplyMigrations context is nil")
	}
	if err := ApplyMigrations(context.Background(), nil); err == nil {
		t.Fatal("expected error when ApplyMigrations pool is nil")
	}
}
