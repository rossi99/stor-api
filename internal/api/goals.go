package api

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"rossi99/stor/internal/store"
)

// maxGoals keeps one household from storing without limit.
const maxGoals = 100

// goalParams checks a goal from the app, all but its pot.
func goalParams(g goal, v viewer) (store.InsertGoalParams, bool) {
	name, note := strings.TrimSpace(g.Name), strings.TrimSpace(g.Note)
	saved, savedOK := pence(g.Saved)
	target, targetOK := pence(g.Target)
	monthly, monthlyOK := pence(g.Monthly)
	p := store.InsertGoalParams{
		HouseholdID: v.household, ID: g.ID, Name: name, SavedPence: saved, TargetPence: target, MonthlyPence: monthly, Note: note,
	}
	if g.BillID != nil {
		p.BillID = pgtype.Text{String: *g.BillID, Valid: true}
	}
	return p, g.ID != "" && len(g.ID) <= 64 && name != "" && utf8.RuneCountInString(name) <= 100 && utf8.RuneCountInString(note) <= 200 &&
		savedOK && saved >= 0 && targetOK && target > 0 && monthlyOK && monthly >= 0
}

// checkPot writes the error response itself when the goal's bill isn't one of the household's savings pots.
func (s *Server) checkPot(w http.ResponseWriter, r *http.Request, p store.InsertGoalParams) bool {
	if !p.BillID.Valid {
		return true
	}
	ok, err := s.q.IsSavingsPot(r.Context(), store.IsSavingsPotParams{HouseholdID: p.HouseholdID, ID: p.BillID.String})
	if err != nil {
		internal(w, r, err)
		return false
	}
	if !ok {
		fail(w, http.StatusBadRequest, "not a savings pot")
	}
	return ok
}

func potTaken(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "goals_bill_key"
}

// createGoal is idempotent on the id the device generates: a retry changes nothing, even if the goal's pot has gone since.
func (s *Server) createGoal(w http.ResponseWriter, r *http.Request, v viewer) {
	var g goal
	if !decode(w, r, &g) {
		return
	}
	params, ok := goalParams(g, v)
	if !ok {
		fail(w, http.StatusBadRequest, "invalid goal")
		return
	}
	existing, err := s.q.CountGoals(r.Context(), store.CountGoalsParams{HouseholdID: v.household, ID: g.ID})
	if err != nil {
		internal(w, r, err)
		return
	}
	if existing.HasID {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if existing.Total >= maxGoals {
		fail(w, http.StatusConflict, "too many goals")
		return
	}
	if !s.checkPot(w, r, params) {
		return
	}
	err = s.q.InsertGoal(r.Context(), params)
	if potTaken(err) {
		fail(w, http.StatusConflict, "that pot already funds a goal")
		return
	}
	if err != nil {
		internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// replaceGoal never creates, so a late save can't bring back a goal someone deleted.
func (s *Server) replaceGoal(w http.ResponseWriter, r *http.Request, v viewer) {
	var g goal
	if !decode(w, r, &g) {
		return
	}
	id := r.PathValue("id")
	mismatch := g.ID != "" && g.ID != id
	g.ID = id
	params, ok := goalParams(g, v)
	if !ok || mismatch {
		fail(w, http.StatusBadRequest, "invalid goal")
		return
	}
	if !s.checkPot(w, r, params) {
		return
	}
	n, err := s.q.ReplaceGoal(r.Context(), store.ReplaceGoalParams(params))
	if potTaken(err) {
		fail(w, http.StatusConflict, "that pot already funds a goal")
		return
	}
	if err != nil {
		internal(w, r, err)
		return
	}
	if n == 0 {
		fail(w, http.StatusNotFound, "no such goal")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteGoal(w http.ResponseWriter, r *http.Request, v viewer) {
	n, err := s.q.DeleteGoal(r.Context(), store.DeleteGoalParams{HouseholdID: v.household, ID: r.PathValue("id")})
	if err != nil {
		internal(w, r, err)
		return
	}
	if n == 0 {
		fail(w, http.StatusNotFound, "no such goal")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
