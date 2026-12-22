// Command restore loads a nightly backup into an empty database.
//
//	DATABASE_URL=postgres://... go run ./cmd/restore -file stor-2027-01-01T030000Z.tar.gz
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"rossi99/stor/internal/backup"
)

func main() {
	path := flag.String("file", "", "backup to restore")
	flag.Parse()
	if err := run(*path, os.Getenv("DATABASE_URL")); err != nil {
		fmt.Fprintln(os.Stderr, "restore:", err)
		os.Exit(1)
	}
	fmt.Println("Restored. Everyone has to sign in again.")
}

func run(path, database string) error {
	if path == "" || database == "" {
		return fmt.Errorf("needs DATABASE_URL and -file")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, database)
	if err != nil {
		return err
	}
	defer pool.Close()
	return backup.Restore(ctx, pool, file)
}
