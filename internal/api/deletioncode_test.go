package api

import (
	"context"
	"testing"
)

func appleAccount(c client, f *fakeProvider, sub, email string) string {
	return c.expect(201, "POST", "/auth/provider", "", provider("apple", f.token(appleClaims(sub, email))))["token"].(string)
}

func TestAppleAccountDeletesWithTheEmailedCode(t *testing.T) {
	c, pool, f := setupProviders(t)
	token := appleAccount(c, f, "a-1", "x1@privaterelay.appleid.com")

	c.expect(401, "DELETE", "/auth/account", token, map[string]string{"code": "123456"})
	c.expect(401, "DELETE", "/auth/account", token, map[string]string{"password": "password-1"})
	c.expect(204, "POST", "/auth/account/code", token, nil)
	email, code := f.mail.last()
	if email != "x1@privaterelay.appleid.com" || len(code) != 6 {
		t.Fatalf("emailed %q to %q", code, email)
	}
	var stored int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM deletion_codes WHERE code_hash = $1`, []byte(code)).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("the code must be stored hashed: %d rows (%v)", stored, err)
	}

	wrong := "000000"
	if code == wrong {
		wrong = "000001"
	}
	c.expect(401, "DELETE", "/auth/account", token, map[string]string{"code": wrong})
	c.expect(204, "DELETE", "/auth/account", token, map[string]string{"code": code})
	c.expect(401, "GET", "/household", token, nil)
	var users int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM users`).Scan(&users); err != nil || users != 0 {
		t.Fatalf("users left = %d (%v)", users, err)
	}
}

func TestDeletionCodeIsSpentByFiveWrongGuesses(t *testing.T) {
	c, pool, f := setupProviders(t)
	token := appleAccount(c, f, "a-1", "x1@privaterelay.appleid.com")
	c.expect(204, "POST", "/auth/account/code", token, nil)
	_, code := f.mail.last()
	wrong := "000000"
	if code == wrong {
		wrong = "000001"
	}
	for range deletionCodeMaxAttempts {
		c.expect(401, "DELETE", "/auth/account", token, map[string]string{"code": wrong})
	}
	c.expect(401, "DELETE", "/auth/account", token, map[string]string{"code": code})
	var left int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM deletion_codes WHERE attempts > $1`, deletionCodeMaxAttempts).Scan(&left); err != nil || left != 0 {
		t.Fatalf("a spent code took another guess: %d rows (%v)", left, err)
	}
	c.expect(429, "POST", "/auth/account/code", token, nil)
	c.expect(401, "GET", "/household", "", nil)
	c.expect(200, "GET", "/household", token, nil)
}

func TestDeletionCodeExpiresAndANewOneReplacesIt(t *testing.T) {
	c, pool, f := setupProviders(t)
	ctx := context.Background()
	token := appleAccount(c, f, "a-1", "x1@privaterelay.appleid.com")
	c.expect(204, "POST", "/auth/account/code", token, nil)
	_, first := f.mail.last()
	c.expect(429, "POST", "/auth/account/code", token, nil)

	if _, err := pool.Exec(ctx, `UPDATE deletion_codes SET sent_at = now() - interval '2 minutes'`); err != nil {
		t.Fatal(err)
	}
	c.expect(204, "POST", "/auth/account/code", token, nil)
	if _, again := f.mail.last(); again == first {
		t.Skip("the new code happened to equal the old one (1 in a million)")
	}
	c.expect(401, "DELETE", "/auth/account", token, map[string]string{"code": first})

	if _, err := pool.Exec(ctx, `UPDATE deletion_codes SET expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	_, second := f.mail.last()
	c.expect(401, "DELETE", "/auth/account", token, map[string]string{"code": second})
}

func TestPasswordAccountsKeepConfirmingWithTheirPassword(t *testing.T) {
	c, _, f := setupProviders(t)
	token := signUp(c, "ana@example.com")
	c.expect(400, "POST", "/auth/account/code", token, nil)
	c.expect(401, "DELETE", "/auth/account", token, map[string]string{"code": "123456"})
	c.expect(401, "POST", "/auth/account/code", "", nil)
	if email, _ := f.mail.last(); email != "" {
		t.Fatalf("a password account was emailed a code at %q", email)
	}
	c.expect(204, "DELETE", "/auth/account", token, map[string]string{"password": "password-1"})
}
