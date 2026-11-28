package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"rossi99/stor/internal/store"
)

const (
	deletionCodeTTL         = 10 * time.Minute
	deletionCodeCooldown    = time.Minute
	deletionCodeMaxAttempts = 5
)

// mailer sends the one-time deletion code to the account's email address.
type mailer interface {
	sendDeletionCode(ctx context.Context, userID pgtype.UUID, email, code string) error
}

// logMailer stands in for a real email provider: it writes the code to the log so the flow can be tried locally.
// shortcut: logs a one-time code (and no address), only fit for development; swap for a provider before release (RCDEV).
type logMailer struct{}

func (logMailer) sendDeletionCode(_ context.Context, userID pgtype.UUID, _ string, code string) error {
	slog.Info("deletion code (dev mailer)", "user", fmt.Sprintf("%x", userID.Bytes), "code", code)
	return nil
}

func hashDeletionCode(userID pgtype.UUID, code string) []byte {
	sum := sha256.Sum256(append(userID.Bytes[:], code...))
	return sum[:]
}

// requestDeletionCode emails a fresh six-digit code to a signed-in Apple or Google account.
// A password account confirms deletion with its password instead, so it has no use for one.
func (s *Server) requestDeletionCode(w http.ResponseWriter, r *http.Request, v viewer) {
	creds, err := s.q.GetCredentials(r.Context(), v.user)
	if err != nil {
		internal(w, r, err)
		return
	}
	if creds.PasswordHash.Valid {
		fail(w, http.StatusBadRequest, "this account confirms with its password")
		return
	}
	email, err := s.q.GetUserEmail(r.Context(), v.user)
	if err != nil {
		internal(w, r, err)
		return
	}
	var sent time.Time
	if old, err := s.q.GetDeletionCodeSentAt(r.Context(), v.user); err == nil {
		sent = old.Time
	} else if !errors.Is(err, pgx.ErrNoRows) {
		internal(w, r, err)
		return
	}
	if time.Since(sent) < deletionCodeCooldown {
		fail(w, http.StatusTooManyRequests, "a code was just sent, wait a minute")
		return
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		internal(w, r, err)
		return
	}
	code := fmt.Sprintf("%06d", n.Int64())
	err = s.q.SaveDeletionCode(r.Context(), store.SaveDeletionCodeParams{
		UserID: v.user, CodeHash: hashDeletionCode(v.user, code),
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(deletionCodeTTL), Valid: true},
	})
	if err == nil {
		err = s.mail.sendDeletionCode(r.Context(), v.user, email, code)
	}
	if err != nil {
		internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkDeletionCode reports whether code is the account's live code. A wrong guess uses one of five attempts,
// and the code is spent by the fifth wrong guess, by expiry, or by the deletion it authorises.
func (s *Server) checkDeletionCode(ctx context.Context, userID pgtype.UUID, code string) (bool, error) {
	ok := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		saved, err := q.GetDeletionCodeForUpdate(ctx, userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if time.Now().After(saved.ExpiresAt.Time) || saved.Attempts >= deletionCodeMaxAttempts {
			return q.DeleteDeletionCode(ctx, userID)
		}
		if subtle.ConstantTimeCompare(saved.CodeHash, hashDeletionCode(userID, code)) == 1 {
			ok = true
			return nil
		}
		return q.CountDeletionCodeAttempt(ctx, userID)
	})
	return ok, err
}
