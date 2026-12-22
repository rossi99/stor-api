package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"

	"rossi99/stor/internal/store"
)

// Per household, so one can't store without limit.
const (
	maxGoals     = 100
	maxEnvelopes = 100
)

// createGoal is idempotent on the id the device generates: a retry changes nothing.
func (s *Server) createGoal(w http.ResponseWriter, r *http.Request, v viewer) {
	var g goal
	if !decode(w, r, &g) {
		return
	}
	name, note := strings.TrimSpace(g.Name), strings.TrimSpace(g.Note)
	saved, savedOK := pence(g.Saved)
	target, targetOK := pence(g.Target)
	monthly, monthlyOK := pence(g.Monthly)
	if g.ID == "" || len(g.ID) > 64 || name == "" || utf8.RuneCountInString(name) > 100 || utf8.RuneCountInString(note) > 200 ||
		!savedOK || saved < 0 || !targetOK || target <= 0 || !monthlyOK || monthly < 0 {
		fail(w, http.StatusBadRequest, "invalid goal")
		return
	}
	others, err := s.q.CountOtherGoals(r.Context(), store.CountOtherGoalsParams{HouseholdID: v.household, ID: g.ID})
	if err != nil {
		internal(w, r, err)
		return
	}
	if others >= maxGoals {
		fail(w, http.StatusConflict, "too many goals")
		return
	}
	err = s.q.InsertGoal(r.Context(), store.InsertGoalParams{
		HouseholdID: v.household, ID: g.ID, Name: name, SavedPence: saved, TargetPence: target, MonthlyPence: monthly, Note: note,
	})
	if err != nil {
		internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type envelope struct {
	Name              string   `json:"name"`
	Spent             float64  `json:"spent"`
	Budget            float64  `json:"budget"`
	Detail            string   `json:"detail"`
	Pace              string   `json:"pace"`
	ThreeMonthAverage *float64 `json:"threeMonthAverage,omitempty"`
}

// setEnvelope creates an envelope or replaces its budget; a budget of 0 removes it.
// Members budget the joint pot and their own ledger, never each other's.
func (s *Server) setEnvelope(w http.ResponseWriter, r *http.Request, v viewer) {
	var body struct {
		Name   string  `json:"name"`
		Budget float64 `json:"budget"`
	}
	if !decode(w, r, &body) {
		return
	}
	slot, ledgerOK := v.slotFor(r.PathValue("ledger"))
	name := strings.TrimSpace(body.Name)
	budget, budgetOK := pence(body.Budget)
	if !ledgerOK || name == "" || utf8.RuneCountInString(name) > 60 || !budgetOK || budget < 0 {
		fail(w, http.StatusBadRequest, "invalid envelope")
		return
	}
	if slot != 0 && slot != v.slot {
		fail(w, http.StatusForbidden, "another member's ledger")
		return
	}
	if budget == 0 {
		if err := s.q.DeleteEnvelope(r.Context(), store.DeleteEnvelopeParams{HouseholdID: v.household, LedgerSlot: slot, Name: name}); err != nil {
			internal(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	others, err := s.q.CountOtherEnvelopes(r.Context(), store.CountOtherEnvelopesParams{HouseholdID: v.household, LedgerSlot: slot, Name: name})
	if err != nil {
		internal(w, r, err)
		return
	}
	if others >= maxEnvelopes {
		fail(w, http.StatusConflict, "too many envelopes")
		return
	}
	err = s.q.UpsertEnvelope(r.Context(), store.UpsertEnvelopeParams{HouseholdID: v.household, LedgerSlot: slot, Name: name, BudgetPence: budget})
	if err != nil {
		internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// envelopesBySlot is month's envelopes for the joint pot and the viewer. Other members' are left out: their category
// totals would say more than the single total the household is meant to see.
func (s *Server) envelopesBySlot(ctx context.Context, v viewer, month time.Time) (map[int16][]envelope, error) {
	rows, err := s.q.ListVisibleEnvelopes(ctx, store.ListVisibleEnvelopesParams{
		HouseholdID: v.household, ViewerSlot: v.slot,
		Month:  pgtype.Timestamptz{Time: month, Valid: true},
		Since:  pgtype.Timestamptz{Time: month.AddDate(0, -3, 0), Valid: true},
		UsedBy: pgtype.Timestamptz{Time: month.AddDate(0, -2, 0), Valid: true},
	})
	if err != nil {
		return nil, err
	}
	out := map[int16][]envelope{}
	for _, row := range rows {
		e := envelope{Name: row.Name, Spent: pounds(row.SpentPence), Budget: pounds(row.BudgetPence), Pace: "Within budget"}
		switch row.Payments {
		case 0:
			e.Detail = "No spending yet"
		case 1:
			e.Detail = "1 payment"
		default:
			e.Detail = fmt.Sprintf("%d payments", row.Payments)
		}
		if row.SpentPence > row.BudgetPence {
			e.Pace = "Over budget"
		}
		if row.HasHistory {
			average := pounds(roundDiv(row.EarlierPence, 3))
			e.ThreeMonthAverage = &average
		}
		out[row.LedgerSlot] = append(out[row.LedgerSlot], e)
	}
	return out, nil
}
