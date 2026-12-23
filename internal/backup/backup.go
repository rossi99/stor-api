// Package backup copies the household data out of Postgres and back in.
package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"rossi99/stor/internal/store"
)

// skipped tables hold short-lived state. Restoring them would revive signed-out sessions and used codes.
var skipped = []string{"backup_runs", "deletion_codes", "invites", "rate_limits", "schema_migrations", "sessions", "sign_up_codes"}

type manifest struct {
	Migrations []string `json:"migrations"`
	// Tables come after every table they reference.
	Tables []table `json:"tables"`
}

type table struct {
	Name    string   `json:"name"`
	Columns []string `json:"columns"`
}

func (t table) copySQL(direction string) string {
	cols := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		cols[i] = pgx.Identifier{c}.Sanitize()
	}
	return fmt.Sprintf("COPY %s (%s) %s", pgx.Identifier{t.Name}.Sanitize(), strings.Join(cols, ", "), direction)
}

// Dump returns a gzipped tar of every kept table, read from one snapshot.
func Dump(ctx context.Context, pool *pgxpool.Pool) ([]byte, error) {
	var out bytes.Buffer
	zip := gzip.NewWriter(&out)
	files := tar.NewWriter(zip)
	add := func(name string, data []byte) error {
		if err := files.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), ModTime: time.Now()}); err != nil {
			return err
		}
		_, err := files.Write(data)
		return err
	}
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		m, err := describe(ctx, tx)
		if err != nil {
			return err
		}
		header, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if err := add("manifest.json", header); err != nil {
			return err
		}
		for _, t := range m.Tables {
			var rows bytes.Buffer
			if _, err := tx.Conn().PgConn().CopyTo(ctx, &rows, t.copySQL("TO STDOUT")); err != nil {
				return fmt.Errorf("back up %s: %w", t.Name, err)
			}
			if err := add(t.Name, rows.Bytes()); err != nil {
				return err
			}
		}
		return nil
	})
	if err := errors.Join(err, files.Close(), zip.Close()); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func describe(ctx context.Context, tx pgx.Tx) (manifest, error) {
	var m manifest
	var sequences int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_sequences WHERE schemaname = 'public'`).Scan(&sequences); err != nil {
		return m, err
	}
	if sequences > 0 {
		return m, errors.New("the schema now has sequences, which backups don't copy yet")
	}
	rows, _ := tx.Query(ctx, `SELECT version FROM schema_migrations ORDER BY version`)
	var err error
	if m.Migrations, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return m, err
	}
	rows, _ = tx.Query(ctx, `
		SELECT c.relname::text, array_agg(a.attname::text ORDER BY a.attnum),
			ARRAY(SELECT DISTINCT f.confrelid::regclass::text FROM pg_constraint f
				WHERE f.conrelid = c.oid AND f.contype = 'f' AND f.confrelid <> c.oid)
		FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped AND a.attgenerated = ''
		WHERE c.relnamespace = 'public'::regnamespace AND c.relkind = 'r' AND c.relname <> ALL ($1)
		GROUP BY c.oid, c.relname ORDER BY c.relname`, skipped)
	type node struct {
		table
		needs []string
	}
	pending, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (n node, err error) {
		return n, row.Scan(&n.Name, &n.Columns, &n.needs)
	})
	if err != nil {
		return m, err
	}
	placed := map[string]bool{}
	for len(pending) > 0 {
		i := slices.IndexFunc(pending, func(n node) bool {
			return !slices.ContainsFunc(n.needs, func(name string) bool { return !placed[name] })
		})
		if i < 0 {
			return m, fmt.Errorf("can't order %s: its references loop or point at a table that isn't backed up", pending[0].Name)
		}
		placed[pending[i].Name] = true
		m.Tables = append(m.Tables, pending[i].table)
		pending = slices.Delete(pending, i, i+1)
	}
	return m, nil
}

// Restore loads a backup into a database with no accounts, then brings its schema up to date.
func Restore(ctx context.Context, pool *pgxpool.Pool, data io.Reader) error {
	zip, err := gzip.NewReader(data)
	if err != nil {
		return err
	}
	files := tar.NewReader(zip)
	first, err := files.Next()
	if err != nil {
		return err
	}
	if first.Name != "manifest.json" {
		return errors.New("not a Stór backup")
	}
	var m manifest
	if err := json.NewDecoder(files).Decode(&m); err != nil {
		return err
	}
	// The rows fit the schema they were copied from, so newer migrations wait until they are in.
	if err := store.MigrateOnly(ctx, pool, m.Migrations); err != nil {
		return err
	}
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var used bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users) OR EXISTS (SELECT 1 FROM households)`).Scan(&used); err != nil {
			return err
		}
		if used {
			return errors.New("this database already has accounts; restore into an empty one")
		}
		for _, t := range m.Tables {
			file, err := files.Next()
			if err != nil {
				return fmt.Errorf("backup is cut short at %s: %w", t.Name, err)
			}
			if file.Name != t.Name {
				return fmt.Errorf("expected %s in the backup, found %s", t.Name, file.Name)
			}
			if _, err := tx.Conn().PgConn().CopyFrom(ctx, files, t.copySQL("FROM STDIN")); err != nil {
				return fmt.Errorf("restore %s: %w", t.Name, err)
			}
		}
		// Reading to the end checks the gzip checksum before anything is committed.
		if _, err := files.Next(); err != io.EOF {
			return fmt.Errorf("unexpected data after the last table: %v", err)
		}
		_, err := io.Copy(io.Discard, zip)
		return err
	})
	if err != nil {
		return err
	}
	return store.Migrate(ctx, pool)
}
