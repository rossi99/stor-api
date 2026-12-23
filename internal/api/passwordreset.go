package api

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"rossi99/stor/internal/store"
)

// Longer than a deletion code, because anyone can ask for a reset without signing in.
const resetCodeDigits = 8

// requestPasswordReset emails a code to a password account. Any other email gets the same 204 and no email.
func (s *Server) requestPasswordReset(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if !decode(w, r, &c) {
		return
	}
	if !c.normalise() {
		fail(w, http.StatusBadRequest, "invalid email")
		return
	}
	if s.mail == nil {
		slog.Error("password reset asked for, but no mail server is set")
		fail(w, http.StatusServiceUnavailable, "email isn't available")
		return
	}
	user, err := s.q.GetUserByEmail(r.Context(), c.Email)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !user.PasswordHash.Valid) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		internal(w, r, err)
		return
	}
	ok, err := s.resets.allow(r.Context(), user.ID.String())
	if err != nil {
		internal(w, r, err)
		return
	}
	if !ok {
		fail(w, http.StatusTooManyRequests, "too many codes sent, try again later")
		return
	}
	s.emailCode(w, r, user.ID, c.Email, resetEmail, resetCodeDigits)
}

// resetPassword swaps the emailed code for a new password, signs out every device and signs this one in.
func (s *Server) resetPassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		credentials
		Code string `json:"code"`
	}
	if !decode(w, r, &body) {
		return
	}
	if !body.normalise() || !validPassword(body.Password) {
		fail(w, http.StatusBadRequest, "invalid email or password")
		return
	}
	user, err := s.q.GetUserByEmail(r.Context(), body.Email)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		internal(w, r, err)
		return
	}
	ok := false
	if err == nil && user.PasswordHash.Valid {
		if ok, err = s.checkDeletionCode(r.Context(), user.ID, body.Code); err != nil {
			internal(w, r, err)
			return
		}
	}
	if !ok {
		fail(w, http.StatusUnauthorized, "invalid or expired code")
		return
	}
	hash, err := hashPassword(body.Password)
	if err != nil {
		internal(w, r, err)
		return
	}
	err = pgx.BeginFunc(r.Context(), s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := q.SetPassword(r.Context(), store.SetPasswordParams{ID: user.ID, PasswordHash: pgtype.Text{String: hash, Valid: true}}); err != nil {
			return err
		}
		if err := q.DeleteDeletionCode(r.Context(), user.ID); err != nil {
			return err
		}
		return q.DeleteUserSessions(r.Context(), user.ID)
	})
	if err != nil {
		internal(w, r, err)
		return
	}
	s.openSession(w, r, user.ID, authSession{Email: body.Email, Method: "password"})
}
