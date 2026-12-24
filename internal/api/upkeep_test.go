package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rossi99/stor/internal/backup"
)

func TestUpkeepBacksUpAndClearsExpiredRows(t *testing.T) {
	status, saved := http.StatusOK, 0
	blob := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != "PUT" || r.Header.Get("X-Vercel-Blob-Access") != "private" || r.Header.Get("X-Vercel-Blob-Store-Id") != "store1" ||
			r.Header.Get("X-Ttl-Days") != "30" || r.URL.Query().Get("pathname") == "" || len(body) == 0 {
			t.Errorf("bad upload: %s %s %v", r.Method, r.URL, r.Header)
		}
		saved++
		w.WriteHeader(status)
	}))
	defer blob.Close()
	c, pool := setupWith(t, Config{CronSecret: "night", Backups: backup.Blob{Token: "vercel_blob_rw_store1_x", URL: blob.URL}})
	ctx := context.Background()
	live, expired := signUp(c, "ana@example.com"), signUp(c, "sam@example.com")
	hash, _ := bearerHash(&http.Request{Header: http.Header{"Authorization": {"Bearer " + expired}}})
	if _, err := pool.Exec(ctx, `UPDATE sessions SET expires_at = now() - interval '1 day' WHERE token_hash = $1`, hash); err != nil {
		t.Fatal(err)
	}

	c.expect(401, "GET", "/internal/upkeep", "", nil)
	c.expect(401, "GET", "/internal/upkeep", live, nil)
	c.expect(503, "GET", "/healthz/backup", "", nil)
	if saved != 0 {
		t.Fatal("a refused call must not back up")
	}

	status = http.StatusForbidden
	c.expect(500, "GET", "/internal/upkeep", "night", nil)
	c.expect(503, "GET", "/healthz/backup", "", nil)

	status = http.StatusOK
	c.expect(204, "GET", "/internal/upkeep", "night", nil)
	c.expect(204, "GET", "/healthz/backup", "", nil)
	var sessions int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM sessions`).Scan(&sessions); err != nil || sessions != 1 {
		t.Fatalf("sessions left = %d (%v)", sessions, err)
	}
	c.expect(200, "GET", "/household", live, nil)
}

func TestUpkeepIsOffWithoutASecret(t *testing.T) {
	c, _ := setup(t)
	c.expect(401, "GET", "/internal/upkeep", "", nil)
	c.expect(401, "GET", "/internal/upkeep", " ", nil)
}

func TestBackupProblemsAreEmailedOnce(t *testing.T) {
	var sent []string
	blob := httptest.NewServer(http.NotFoundHandler())
	defer blob.Close()
	c, pool := setupWith(t, Config{CronSecret: "night", Backups: backup.Blob{Token: "vercel_blob_rw_store1_x", URL: blob.URL},
		alert: func(_ context.Context, _, text string) error {
			sent = append(sent, text)
			return errors.New("a mail failure must not reach the app")
		}})
	run := func(query string) {
		t.Helper()
		if _, err := pool.Exec(context.Background(), query); err != nil {
			t.Fatal(err)
		}
	}
	token := signUp(c, "ana@example.com")
	run(`INSERT INTO backup_runs (bytes) VALUES (1)`)
	c.expect(200, "GET", "/household", token, nil)
	if len(sent) != 0 {
		t.Fatalf("warned with a recent backup: %q", sent)
	}

	c.expect(500, "GET", "/internal/upkeep", "night", nil)
	run(`UPDATE backup_runs SET finished_at = now() - interval '51 hours'`)
	c.expect(200, "GET", "/household", token, nil)
	if len(sent) != 1 || !strings.Contains(sent[0], "backup failed") {
		t.Fatalf("want one warning about the failed backup, got %q", sent)
	}

	run(`UPDATE rate_limits SET full_at = now() WHERE key = 'alerts:backups'`)
	c.expect(200, "GET", "/household", token, nil)
	c.expect(200, "GET", "/household", token, nil)
	if len(sent) != 2 || !strings.Contains(sent[1], "no backup for over two days") {
		t.Fatalf("want one warning about missed backups, got %q", sent)
	}
}
