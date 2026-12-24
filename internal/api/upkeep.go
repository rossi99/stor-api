package api

import (
	"context"
	"crypto/subtle"
	"log/slog"
	"net/http"

	"rossi99/stor/internal/backup"
)

// upkeep is the host's nightly job: back up, then clear rows that have expired.
func (s *Server) upkeep(w http.ResponseWriter, r *http.Request) {
	want := "Bearer " + s.cronSecret
	if s.cronSecret == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(want)) != 1 {
		fail(w, http.StatusUnauthorized, "missing token")
		return
	}
	// Clearing up still runs when the backup fails, and the failure is still reported.
	backupErr := s.backUp(r.Context())
	if backupErr != nil {
		s.warnAboutBackups(r.Context(), "Last night's backup failed: "+backupErr.Error())
	}
	for _, clear := range []func(context.Context) error{
		s.q.DeleteStaleRateLimits, s.q.DeleteExpiredSessions, s.q.DeleteExpiredInvites, s.q.DeleteExpiredDeletionCodes,
		s.q.DeleteExpiredSignUpCodes,
	} {
		if err := clear(r.Context()); err != nil {
			internal(w, r, err)
			return
		}
	}
	if backupErr != nil {
		internal(w, r, backupErr)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) backUp(ctx context.Context) error {
	data, err := backup.Dump(ctx, s.pool)
	if err != nil {
		return err
	}
	if err := s.backups.Save(ctx, data); err != nil {
		return err
	}
	return s.q.RecordBackup(ctx, int64(len(data)))
}

// backupHealth fails once two nights have been missed, for a monitor to watch.
func (s *Server) backupHealth(w http.ResponseWriter, r *http.Request) {
	ok, err := s.q.BackedUpRecently(r.Context())
	if err != nil {
		internal(w, r, err)
		return
	}
	if !ok {
		fail(w, http.StatusServiceUnavailable, "no recent backup")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// watchingBackups checks for missed backups when someone opens the app, because the nightly job can't
// report that it never started. The check runs after the response is written.
func (s *Server) watchingBackups(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r)
		if s.alert == nil {
			return
		}
		ok, err := s.q.BackedUpRecently(r.Context())
		if err != nil {
			slog.Error("backup check", "err", err)
		} else if !ok {
			s.warnAboutBackups(r.Context(), "There has been no backup for over two days.")
		}
	}
}

// warnAboutBackups emails whoever runs the server, at most every 12 hours.
func (s *Server) warnAboutBackups(ctx context.Context, problem string) {
	if s.alert == nil {
		return
	}
	ok, err := s.alerts.allow(ctx, "backups")
	if err == nil && ok {
		err = s.alert(ctx, "Stór backups need attention", problem+"\r\n\r\nThe steps are in docs/hosting.md.")
	}
	if err != nil {
		slog.Error("backup warning not sent", "err", err)
	}
}
