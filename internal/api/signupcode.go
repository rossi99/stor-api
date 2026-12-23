package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"rossi99/stor/internal/store"
)

func hashSignUpCode(email, code string) []byte {
	sum := sha256.Sum256([]byte(email + "\n" + code))
	return sum[:]
}

// requestSignUpCode emails a code that proves the address is theirs. Without it, someone could register another
// person's email and still be in the household when its owner arrives.
func (s *Server) requestSignUpCode(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if !decode(w, r, &c) {
		return
	}
	if !c.normalise() {
		fail(w, http.StatusBadRequest, "invalid email")
		return
	}
	if s.mail == nil {
		slog.Error("sign-up code asked for, but no mail server is set")
		fail(w, http.StatusServiceUnavailable, "email isn't available")
		return
	}
	_, err := s.q.GetUserByEmail(r.Context(), c.Email)
	if err == nil {
		fail(w, http.StatusConflict, "email taken")
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		internal(w, r, err)
		return
	}
	ok, err := s.codes.allow(r.Context(), c.Email)
	if err != nil {
		internal(w, r, err)
		return
	}
	if !ok {
		fail(w, http.StatusTooManyRequests, "too many codes sent, try again later")
		return
	}
	code, err := newCode(openCodeDigits)
	if err != nil {
		internal(w, r, err)
		return
	}
	saved, err := s.q.SaveSignUpCode(r.Context(), store.SaveSignUpCodeParams{
		Email: c.Email, CodeHash: hashSignUpCode(c.Email, code),
		ExpiresAt:    pgtype.Timestamptz{Time: time.Now().Add(deletionCodeTTL), Valid: true},
		CooldownSecs: deletionCodeCooldown.Seconds(),
	})
	if err != nil {
		internal(w, r, err)
		return
	}
	if saved == 0 {
		fail(w, http.StatusTooManyRequests, "a code was just sent, wait a minute")
		return
	}
	if err := s.mail.sendCode(r.Context(), pgtype.UUID{}, c.Email, signUpEmail, code); err != nil {
		internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkSignUpCode uses up one of the code's five tries before comparing it, so guesses sent together all count.
func (s *Server) checkSignUpCode(ctx context.Context, email, code string) (bool, error) {
	hash, err := s.q.TrySignUpCode(ctx, store.TrySignUpCodeParams{Email: email, MaxAttempts: deletionCodeMaxAttempts})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil && subtle.ConstantTimeCompare(hash, hashSignUpCode(email, code)) == 1, err
}
