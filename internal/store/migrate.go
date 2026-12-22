package store

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrate applies each unapplied migration in name order, one transaction per file.
// Forward-only: undo a migration by writing a new one.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	return MigrateOnly(ctx, pool, names)
}

// MigrateOnly applies just the named migrations, for restoring data that is older than the current schema.
func MigrateOnly(ctx context.Context, pool *pgxpool.Pool, names []string) error {
	var ready bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&ready); err != nil {
		return err
	}
	if !ready {
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			// IF NOT EXISTS alone still fails when two processes create the table at once.
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(7210001)`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
				version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`)
			return err
		})
		if err != nil {
			return err
		}
	}
	// One query settles the usual case, since a hosted process starts often and rarely has anything to apply.
	rows, _ := pool.Query(ctx, `SELECT version FROM schema_migrations`)
	applied, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(slices.Values(names)) {
		if slices.Contains(applied, name) {
			continue
		}
		sql, err := migrations.ReadFile(name)
		if err != nil {
			return err
		}
		err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			// Serialises concurrent starts so two processes never apply the same file.
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(7210001)`); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1) ON CONFLICT DO NOTHING`, name)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			_, err = tx.Exec(ctx, string(sql))
			return err
		})
		if err != nil {
			return fmt.Errorf("migrate %s: %w", name, err)
		}
	}
	return nil
}
