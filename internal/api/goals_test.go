package api

import (
	"context"
	"testing"
)

func TestCreateGoal(t *testing.T) {
	c, pool := setup(t)
	ana := signUp(c, "ana@example.com")
	sam := signUp(c, "sam@example.com")
	join(c, sam, invite(c, ana))

	goal := map[string]any{"id": "g-1", "name": " House deposit ", "saved": 250.5, "target": 20000, "monthly": 300, "note": ""}
	c.expect(204, "POST", "/goals", ana, goal)
	c.expect(204, "PUT", "/goals/g-1/monthly", sam, map[string]float64{"monthly": 350})
	// A late retry must not undo what changed since.
	c.expect(204, "POST", "/goals", ana, goal)

	goals := c.expect(200, "GET", "/household", sam, nil)["goals"].([]any)
	if g := goals[0].(map[string]any); len(goals) != 1 || g["id"] != "g-1" || g["name"] != "House deposit" ||
		g["saved"] != 250.5 || g["target"] != 20000.0 || g["monthly"] != 350.0 {
		t.Fatalf("Sam sees goals %v", goals)
	}

	for key, value := range map[string]any{"id": "", "name": "  ", "saved": -1, "target": 0, "monthly": -1} {
		c.expect(400, "POST", "/goals", ana, with(goal, key, value))
	}

	if _, err := pool.Exec(context.Background(), `INSERT INTO goals (household_id, id, name, target_pence)
		SELECT household_id, 'x' || n, 'Goal', 100 FROM members, generate_series(1, 99) n WHERE slot = 1`); err != nil {
		t.Fatal(err)
	}
	c.expect(409, "POST", "/goals", ana, with(goal, "id", "g-2"))
	c.expect(204, "POST", "/goals", ana, goal)
}

func goalsByID(c client, token string) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, g := range c.expect(200, "GET", "/household", token, nil)["goals"].([]any) {
		out[g.(map[string]any)["id"].(string)] = g.(map[string]any)
	}
	return out
}

func TestReplaceAndDeleteGoal(t *testing.T) {
	c, _ := setup(t)
	ana := signUp(c, "ana@example.com")
	other := signUp(c, "other@example.com")
	goal := map[string]any{"id": "g-1", "name": "Holiday", "saved": 0, "target": 1000, "monthly": 50, "note": ""}
	c.expect(404, "PUT", "/goals/g-1", ana, goal)
	c.expect(204, "POST", "/goals", ana, goal)

	c.expect(204, "PUT", "/goals/g-1", ana, map[string]any{"id": "g-1", "name": "Japan", "saved": 120.5, "target": 2000, "monthly": 75, "note": "Spring"})
	if g := goalsByID(c, ana)["g-1"]; g["name"] != "Japan" || g["saved"] != 120.5 || g["target"] != 2000.0 || g["monthly"] != 75.0 ||
		g["note"] != "Spring" || g["billId"] != nil {
		t.Fatalf("replaced goal = %v", g)
	}
	c.expect(400, "PUT", "/goals/g-1", ana, with(goal, "id", "g-2"))
	c.expect(400, "PUT", "/goals/g-1", ana, with(goal, "target", 0))
	c.expect(404, "PUT", "/goals/g-1", other, goal)
	c.expect(404, "DELETE", "/goals/g-1", other, nil)

	c.expect(204, "DELETE", "/goals/g-1", ana, nil)
	c.expect(404, "DELETE", "/goals/g-1", ana, nil)
	if got := goalsByID(c, ana); len(got) != 0 {
		t.Fatalf("after delete = %v", got)
	}
}

func TestGoalFundedByPot(t *testing.T) {
	c, _ := setup(t)
	ana := signUp(c, "ana@example.com")
	other := signUp(c, "other@example.com")
	pot := bill("away", "Holiday", "saving", 150)
	c.expect(204, "PUT", "/bills/away", ana, pot)
	c.expect(204, "PUT", "/bills/rent", ana, bill("rent", "Home", "bill", 900))
	c.expect(204, "PUT", "/bills/theirs", other, bill("theirs", "Holiday", "saving", 10))

	goal := map[string]any{"id": "g-1", "name": "Holiday", "saved": 0, "target": 1000, "monthly": 40, "note": "", "billId": "away"}
	for _, id := range []string{"rent", "theirs", "missing", ""} {
		c.expect(400, "POST", "/goals", ana, with(goal, "billId", id))
	}
	c.expect(204, "POST", "/goals", ana, goal)
	// Two goals on one pot would each count the same money.
	c.expect(409, "POST", "/goals", ana, with(goal, "id", "g-2"))
	c.expect(204, "POST", "/goals", ana, with(with(goal, "id", "g-2"), "billId", nil))
	c.expect(409, "PUT", "/goals/g-2", ana, with(goal, "id", "g-2"))

	check := func(step string, billID any, monthly float64) {
		t.Helper()
		if g := goalsByID(c, ana)["g-1"]; g["billId"] != billID || g["monthly"] != monthly {
			t.Fatalf("%s: goal = %v, want bill %v and monthly %v", step, g, billID, monthly)
		}
	}
	check("linked", "away", 150)
	c.expect(409, "PUT", "/goals/g-1/monthly", ana, map[string]float64{"monthly": 60})
	c.expect(204, "PUT", "/bills/away", ana, with(pot, "frequency", "yearly"))
	check("a yearly pot", "away", 12.5)
	c.expect(204, "PUT", "/bills/away", ana, with(pot, "months", []int{6, 12}))
	check("a pot for two months of the year", "away", 25)
	c.expect(204, "PUT", "/bills/away", ana, with(pot, "kind", "pot"))
	check("no longer a savings pot", nil, 40)
	c.expect(204, "PUT", "/goals/g-1/monthly", ana, map[string]float64{"monthly": 60})
	c.expect(204, "PUT", "/bills/away", ana, pot)
	check("a savings pot again", "away", 150)

	c.expect(204, "DELETE", "/bills/away", ana, nil)
	check("pot deleted", nil, 60)
	// A retry of the original POST still succeeds, though its pot is gone.
	c.expect(204, "POST", "/goals", ana, goal)
}

func TestDeleteTransaction(t *testing.T) {
	c, _ := setup(t)
	ana := signUp(c, "ana@example.com")
	sam := signUp(c, "sam@example.com")
	join(c, sam, invite(c, ana))
	c.expect(204, "POST", "/transactions", ana, txn("joint", "joint", -40))
	c.expect(204, "POST", "/transactions", ana, txn("a-own", "you", -5))
	c.expect(204, "POST", "/transactions", ana, txn("a-keep", "you", -6))

	c.expect(404, "DELETE", "/transactions/a-own", sam, nil)
	c.expect(204, "DELETE", "/transactions/joint", sam, nil)
	c.expect(204, "DELETE", "/transactions/a-own", ana, nil)
	c.expect(404, "DELETE", "/transactions/a-own", ana, nil)
	if got := transactions(c, ana); len(got) != 1 || got["a-keep"] == nil {
		t.Fatalf("left = %v", got)
	}
}
