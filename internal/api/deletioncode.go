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
	if s.mail == nil {
		slog.Error("deletion code asked for, but no mail server is set")
		fail(w, http.StatusServiceUnavailable, "email isn't available")
		return
	}
	email, err := s.q.GetUserEmail(r.Context(), v.user)
	if err != nil {
		internal(w, r, err)
		return
	}
	s.emailCode(w, r, v.user, email, deletionEmail, 6)
}

// emailCode saves a fresh code of that many digits, replacing the account's earlier one, and emails it.
// Password accounts use their one code to reset and Apple or Google accounts to delete, so the two never mix.
func (s *Server) emailCode(w http.ResponseWriter, r *http.Request, userID pgtype.UUID, email string, about codeEmail, digits int) {
	var sent time.Time
	if old, err := s.q.GetDeletionCodeSentAt(r.Context(), userID); err == nil {
		sent = old.Time
	} else if !errors.Is(err, pgx.ErrNoRows) {
		internal(w, r, err)
		return
	}
	if time.Since(sent) < deletionCodeCooldown {
		fail(w, http.StatusTooManyRequests, "a code was just sent, wait a minute")
		return
	}
	code, err := newCode(digits)
	if err != nil {
		internal(w, r, err)
		return
	}
	err = s.q.SaveDeletionCode(r.Context(), store.SaveDeletionCodeParams{
		UserID: userID, CodeHash: hashDeletionCode(userID, code),
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(deletionCodeTTL), Valid: true},
	})
	if err == nil {
		err = s.mail.sendCode(r.Context(), userID, email, about, code)
	}
	if err != nil {
		internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func newCode(digits int) (string, error) {
	limit := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(digits)), nil)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%0*d", digits, n.Int64()), nil
}

// checkDeletionCode reports whether code is the account's live code. A wrong guess uses one of five attempts,
// and the code is spent by the fifth wrong guess, by expiry, or by the deletion or password reset it authorises.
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
			// The row stays until the nightly clear-up, so guessing out a code doesn't skip the wait for the next.
			return nil
		}
		if subtle.ConstantTimeCompare(saved.CodeHash, hashDeletionCode(userID, code)) == 1 {
			ok = true
			return nil
		}
		return q.CountDeletionCodeAttempt(ctx, userID)
	})
	return ok, err
}
