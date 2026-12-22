package backup

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"rossi99/stor/internal/store"
)

// database makes an empty database, so these tests can run beside the API's.
func database(t *testing.T, name string) *pgxpool.Pool {
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("TEST_DATABASE_URL not set; run `task test`")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close(ctx) })
	drop := "DROP DATABASE IF EXISTS " + name + " WITH (FORCE)"
	for _, sql := range []string{drop, "CREATE DATABASE " + name} {
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { admin.Exec(ctx, drop) })
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
}

func contents(t *testing.T, pool *pgxpool.Pool, table string) string {
	t.Helper()
	var out string
	err := pool.QueryRow(context.Background(), fmt.Sprintf(`SELECT coalesce(string_agg(t::text, E'\n' ORDER BY t::text), '') FROM %s t`, table)).Scan(&out)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestProcessesCanStartTogetherOnAnEmptyDatabase(t *testing.T) {
	pool := database(t, "stor_backup_to")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := store.Migrate(context.Background(), pool); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

func TestBackupRestoresEveryKeptTable(t *testing.T) {
	ctx := context.Background()
	from := database(t, "stor_backup_from")
	if err := store.Migrate(ctx, from); err != nil {
		t.Fatal(err)
	}
	exec(t, from, `INSERT INTO users (id, email, password_hash) VALUES
		('00000000-0000-0000-0000-000000000001', 'ana@example.com', 'hash'), ('00000000-0000-0000-0000-000000000002', 'sam@example.com', NULL)`)
	exec(t, from, `INSERT INTO households (id, top_up_day) VALUES ('00000000-0000-0000-0000-00000000000a', 25)`)
	exec(t, from, `INSERT INTO members (household_id, slot, user_id, name) VALUES
		('00000000-0000-0000-0000-00000000000a', 1, '00000000-0000-0000-0000-000000000001', E'Ana\t"M"\nÓ'), ('00000000-0000-0000-0000-00000000000a', 2, NULL, '')`)
	exec(t, from, `INSERT INTO goals (household_id, id, name, target_pence) VALUES ('00000000-0000-0000-0000-00000000000a', 'g', 'Holiday', 100000)`)
	exec(t, from, `INSERT INTO sessions VALUES ('\x01', '00000000-0000-0000-0000-000000000001', now() + interval '1 day')`)

	data, err := Dump(ctx, from)
	if err != nil {
		t.Fatal(err)
	}
	to := database(t, "stor_backup_to")
	if err := Restore(ctx, to, bytes.NewReader(data[:len(data)-20])); err == nil {
		t.Fatal("restored a damaged backup")
	}
	if contents(t, to, "users") != "" {
		t.Fatal("a failed restore left rows behind")
	}
	if err := Restore(ctx, to, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	rows, _ := from.Query(ctx, `SELECT tablename::text FROM pg_tables WHERE schemaname = 'public'`)
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(tables) < 8 {
		t.Fatal(tables, err)
	}
	for _, name := range tables {
		got := contents(t, to, name)
		if slices.Contains(skipped, name) {
			if name != "schema_migrations" && got != "" {
				t.Errorf("%s should not be backed up", name)
			}
		} else if want := contents(t, from, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if err := Restore(ctx, to, bytes.NewReader(data)); err == nil {
		t.Fatal("restored over existing accounts")
	}
}

func TestOlderBackupGetsNewerMigrations(t *testing.T) {
	ctx := context.Background()
	from := database(t, "stor_backup_from")
	if err := store.MigrateOnly(ctx, from, []string{"migrations/0001_init.sql"}); err != nil {
		t.Fatal(err)
	}
	exec(t, from, `INSERT INTO users (email, password_hash) VALUES ('ana@example.com', 'hash')`)
	data, err := Dump(ctx, from)
	if err != nil {
		t.Fatal(err)
	}
	to := database(t, "stor_backup_to")
	if err := Restore(ctx, to, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if contents(t, to, "users") == "" || contents(t, to, "bills") != "" {
		t.Fatal("the restored database should hold the account and the newer tables")
	}
}
