package drivers

import (
	"embed"
	"errors"
	"fmt"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
)

// migrationFiles embeds the golang-migrate SQL files so the OSS assure binary
// is self-sufficient — it can bring an empty Postgres up to schema on boot
// with no external migrate CLI or init container required.
//
//go:embed migrations/*.sql
var migrationFiles embed.FS

// RunMigrations applies all pending schema migrations against the database at
// dsn. It is idempotent — golang-migrate tracks applied versions in the
// schema_migrations table, so calling it on every server start is safe.
//
// dsn is a standard Postgres URL, e.g.
//
//	postgres://user:pass@host:5432/assure?sslmode=disable
func RunMigrations(dsn string) error {
	src, err := iofs.New(migrationFiles, "migrations")
	if err != nil {
		return fmt.Errorf("drivers: load embedded migrations: %w", err)
	}

	// golang-migrate's pgx/v5 driver expects the "pgx5://" scheme.
	migrateURL := dsn
	switch {
	case hasPrefix(dsn, "postgres://"):
		migrateURL = "pgx5://" + dsn[len("postgres://"):]
	case hasPrefix(dsn, "postgresql://"):
		migrateURL = "pgx5://" + dsn[len("postgresql://"):]
	}

	m, err := migrate.NewWithSourceInstance("iofs", src, migrateURL)
	if err != nil {
		return fmt.Errorf("drivers: init migrator: %w", err)
	}
	defer m.Close()

	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("drivers: apply migrations: %w", err)
	}
	return nil
}

func hasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}

// ensure the pgx migrate driver package is linked even though it registers
// itself purely via an init() side effect.
var _ = pgx.Postgres{}
