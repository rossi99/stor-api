package api

import (
	"context"
	"testing"
	"time"
)

func deleteAccount(c client, token string) {
	c.expect(204, "DELETE", "/auth/account", token, map[string]string{"password": "password-1"})
}

func roles(c client, token string) map[string]any {
	out := map[string]any{}
	for _, m := range members(c, token) {
		out[m["ledger"].(string)] = m["role"]
	}
	return out
}

func TestOnlyOwnerInvitesAndResizes(t *testing.T) {
	c, _ := setup(t)
	ana := signUp(c, "ana@example.com")
	sam := signUp(c, "sam@example.com")
	c.expect(204, "PUT", "/household/size", ana, map[string]int{"size": 3})
	join(c, sam, invite(c, ana))

	c.expect(403, "POST", "/household/invites", sam, nil)
	c.expect(403, "PUT", "/household/size", sam, map[string]int{"size": 4})
	if got := members(c, ana); len(got) != 3 {
		t.Fatalf("a refused resize left %d members", len(got))
	}
	if r := roles(c, sam); r["you"] != "member" || r["partner"] != "owner" || r["third"] != "" {
		t.Fatalf("roles for Sam = %v", r)
	}
	c.expect(201, "POST", "/household/invites", ana, nil)
}

func TestOwnerLeaves(t *testing.T) {
	c, pool := setup(t)
	ana := signUp(c, "ana@example.com")
	sam := signUp(c, "sam@example.com")
	dan := signUp(c, "dan@example.com")
	c.expect(204, "PUT", "/household/size", ana, map[string]int{"size": 3})
	join(c, sam, invite(c, ana))
	join(c, dan, invite(c, ana))
	c.expect(204, "PUT", "/household/members", ana, []map[string]any{
		{"ledger": "you", "name": "Ana", "netPay": 3000}, {"ledger": "partner", "name": "Sam", "netPay": 2000},
		{"ledger": "third", "name": "Dan", "netPay": 1000},
	})
	c.expect(204, "PUT", "/bills/rent", ana, bill("rent", "Home", "bill", 1000))
	c.expect(204, "PUT", "/ledgers/you/envelopes", ana, budget("Groceries", 40))

	now := time.Now().UTC()
	month := now.Format("2006-01")
	last := time.Date(now.Year(), now.Month()-1, 1, 0, 0, 0, 0, time.UTC).Format("2006-01")
	for _, m := range []string{month, last} {
		c.expect(204, "PUT", "/plan/transfers", ana, map[string]any{"month": m, "key": "pot:Home", "done": true})
	}
	// Ana leaves a code behind, for a seat freed by adding a fourth.
	c.expect(204, "PUT", "/household/size", ana, map[string]int{"size": 4})
	leftover := invite(c, ana)
	deleteAccount(c, ana)

	// £3,000 comes in and £1,000 goes on rent, so Sam and Dan get £1,000 each and nothing goes to Ana's empty seat.
	plan := planFor(c, sam, month)
	if plan["hub"] != "you" || planFor(c, dan, month)["hub"] != "third" {
		t.Fatalf("hub = %v for Sam", plan["hub"])
	}
	if plan["income"] != 3000.0 || plan["cashEach"] != 1000.0 || plan["stays"] != 1000.0 || len(listed(plan, "cashAccounts")) != 2 {
		t.Fatalf("plan = %v", plan)
	}
	want := []string{"pay:3", "pot:Home", "cash:3"}
	transfers := listed(plan, "transfers")
	if len(transfers) != len(want) {
		t.Fatalf("transfers = %v", transfers)
	}
	for i, tr := range transfers {
		if tr["key"] != want[i] || tr["done"] != false {
			t.Fatalf("transfer %d = %v, want %s not done", i, tr, want[i])
		}
	}
	var ticks, envelopes int
	if err := pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM transfer_ticks), (SELECT count(*) FROM envelopes)`).Scan(&ticks, &envelopes); err != nil {
		t.Fatal(err)
	}
	if ticks != 1 || envelopes != 0 {
		t.Fatalf("%d ticks and %d envelopes left, want only last month's tick", ticks, envelopes)
	}

	// Ana can't come back on the old code. Sam now decides, and whoever takes seat 1 is only a member.
	ana = signUp(c, "ana@example.com")
	c.expect(404, "POST", "/household/join", ana, map[string]string{"code": leftover})
	c.expect(403, "POST", "/household/invites", dan, nil)
	join(c, ana, invite(c, sam))
	c.expect(403, "POST", "/household/invites", ana, nil)
	if r := roles(c, ana); r["you"] != "member" || r["partner"] != "owner" {
		t.Fatalf("roles for the returning Ana = %v", r)
	}
	if hub := planFor(c, ana, month)["hub"]; hub != "partner" {
		t.Fatalf("hub after someone takes seat 1 = %v", hub)
	}
}

func TestMemberLeavesTheirTicksBehind(t *testing.T) {
	c, _ := setup(t)
	ana := signUp(c, "ana@example.com")
	sam := signUp(c, "sam@example.com")
	join(c, sam, invite(c, ana))
	profile := []map[string]any{{"ledger": "you", "name": "Ana", "netPay": 3000}, {"ledger": "partner", "name": "Sam", "netPay": 2000}}
	c.expect(204, "PUT", "/household/members", ana, profile)
	c.expect(204, "PUT", "/bills/rent", ana, bill("rent", "Home", "bill", 1000))
	month := time.Now().UTC().Format("2006-01")
	for _, key := range []string{"pay:2", "cash:2", "pot:Home"} {
		c.expect(204, "PUT", "/plan/transfers", ana, map[string]any{"month": month, "key": key, "done": true})
	}
	deleteAccount(c, sam)

	cara := signUp(c, "cara@example.com")
	join(c, cara, invite(c, ana))
	c.expect(204, "PUT", "/household/members", ana, profile)
	for _, tr := range listed(planFor(c, ana, month), "transfers") {
		if want := tr["key"] == "pot:Home"; tr["done"] != want {
			t.Fatalf("transfer %v done = %v, want %v", tr["key"], tr["done"], want)
		}
	}
}
