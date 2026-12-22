package api

import (
	"context"
	"testing"
	"time"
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

// envelopesOn is one ledger's envelopes by name, as the token's owner sees them.
func envelopesOn(c client, token, ledger string) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, l := range c.expect(200, "GET", "/household", token, nil)["ledgers"].([]any) {
		if summary := l.(map[string]any); summary["ledger"] == ledger {
			for _, e := range summary["envelopes"].([]any) {
				out[e.(map[string]any)["name"].(string)] = e.(map[string]any)
			}
		}
	}
	return out
}

func budget(name string, amount float64) map[string]any {
	return map[string]any{"name": name, "budget": amount}
}

func TestEnvelopes(t *testing.T) {
	c, _ := setup(t)
	ana := signUp(c, "ana@example.com")
	sam := signUp(c, "sam@example.com")
	join(c, sam, invite(c, ana))

	c.expect(204, "PUT", "/ledgers/joint/envelopes", ana, budget("Groceries", 300))
	c.expect(204, "PUT", "/ledgers/joint/envelopes", sam, budget("Groceries", 50))
	c.expect(204, "PUT", "/ledgers/joint/envelopes", ana, budget("Transport", 80))
	c.expect(204, "PUT", "/ledgers/you/envelopes", sam, budget("Groceries", 20))
	c.expect(403, "PUT", "/ledgers/partner/envelopes", ana, budget("Groceries", 20))
	c.expect(400, "PUT", "/ledgers/third/envelopes", ana, budget("Groceries", 20))
	c.expect(400, "PUT", "/ledgers/joint/envelopes", ana, budget(" ", 20))
	c.expect(400, "PUT", "/ledgers/joint/envelopes", ana, budget("Groceries", -1))

	c.expect(204, "POST", "/transactions", ana, txn("j1", "joint", -40))
	c.expect(204, "POST", "/transactions", sam, txn("j2", "joint", -12.5))
	c.expect(204, "POST", "/transactions", sam, txn("refund", "joint", 5))
	c.expect(204, "POST", "/transactions", sam, txn("s1", "you", -7))

	joint := envelopesOn(c, ana, "joint")
	if g := joint["Groceries"]; len(joint) != 2 || g["budget"] != 50.0 || g["spent"] != 52.5 || g["detail"] != "2 payments" ||
		g["pace"] != "Over budget" || g["threeMonthAverage"] != nil {
		t.Fatalf("joint envelopes = %v", joint)
	}
	if tr := joint["Transport"]; tr["spent"] != 0.0 || tr["detail"] != "No spending yet" || tr["pace"] != "Within budget" {
		t.Fatalf("transport = %v", tr)
	}
	if own := envelopesOn(c, sam, "you"); own["Groceries"]["spent"] != 7.0 || own["Groceries"]["detail"] != "1 payment" {
		t.Fatalf("Sam's own envelopes = %v", own)
	}
	if leaked := envelopesOn(c, ana, "partner"); len(leaked) != 0 {
		t.Fatalf("Ana sees Sam's envelopes: %v", leaked)
	}

	c.expect(204, "PUT", "/ledgers/joint/envelopes", ana, budget("Transport", 0))
	c.expect(204, "PUT", "/ledgers/joint/envelopes", ana, budget("Transport", 0))
	if joint := envelopesOn(c, ana, "joint"); len(joint) != 1 {
		t.Fatalf("after removing transport = %v", joint)
	}
}

func TestEnvelopeAverageNeedsThreeMonths(t *testing.T) {
	c, _ := setup(t)
	ana := signUp(c, "ana@example.com")
	c.expect(204, "PUT", "/ledgers/joint/envelopes", ana, budget("Groceries", 300))
	month, _ := planMonth("")
	spend := func(id string, monthsAgo int, amount float64) {
		date := month.AddDate(0, -monthsAgo, 10).Format(time.RFC3339)
		c.expect(204, "POST", "/transactions", ana, with(txn(id, "joint", amount), "date", date))
	}
	average := func() any { return envelopesOn(c, ana, "joint")["Groceries"]["threeMonthAverage"] }

	spend("a", 1, -90)
	spend("b", 2, -60)
	if got := average(); got != nil {
		t.Fatalf("average after two months = %v", got)
	}
	spend("c", 3, -30)
	spend("d", 4, -999)
	if got := average(); got != 60.0 {
		t.Fatalf("average = %v, want 60", got)
	}
}

func TestEnvelopesBlockJoining(t *testing.T) {
	c, _ := setup(t)
	ana := signUp(c, "ana@example.com")
	cara := signUp(c, "cara@example.com")
	c.expect(204, "PUT", "/ledgers/joint/envelopes", cara, budget("Groceries", 300))
	c.expect(409, "POST", "/household/join", cara, map[string]string{"code": invite(c, ana)})
}
