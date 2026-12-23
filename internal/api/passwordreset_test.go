package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func setupResets(t *testing.T) (client, *pgxpool.Pool, *captureMailer) {
	mail := &captureMailer{}
	c, pool := setupWith(t, Config{mailer: mail})
	return c, pool, mail
}

func reset(email, code, password string) map[string]string {
	return map[string]string{"email": email, "code": code, "password": password}
}

func wrongCode(code string) string {
	if code == "00000000" {
		return "00000001"
	}
	return "00000000"
}

func TestPasswordReset(t *testing.T) {
	c, _, mail := setupResets(t)
	old := signUp(c, "ana@example.com")
	other := signUp(c, "sam@example.com")
	c.expect(204, "POST", "/household/setup-complete", old, nil)

	c.expect(204, "POST", "/auth/password/code", "", map[string]string{"email": " ANA@example.com"})
	email, code := mail.last()
	if email != "ana@example.com" || len(code) != resetCodeDigits {
		t.Fatalf("emailed %q to %q", code, email)
	}
	c.expect(429, "POST", "/auth/password/code", "", map[string]string{"email": "ana@example.com"})

	c.expect(400, "POST", "/auth/password", "", reset("ana@example.com", code, "short"))
	c.expect(401, "POST", "/auth/password", "", reset("ana@example.com", wrongCode(code), "password-2"))
	c.expect(401, "POST", "/auth/password", "", reset("sam@example.com", code, "password-2"))
	c.expect(401, "POST", "/auth/password", "", reset("nobody@example.com", code, "password-2"))
	c.expect(200, "GET", "/household", old, nil)

	session := c.expect(200, "POST", "/auth/password", "", reset("Ana@Example.com", code, "password-2"))
	if session["email"] != "ana@example.com" || session["hasCompletedSetup"] != true || session["method"] != "password" {
		t.Fatalf("reset session = %v", session)
	}
	c.expect(200, "GET", "/household", session["token"].(string), nil)
	c.expect(401, "GET", "/household", old, nil)
	c.expect(200, "GET", "/household", other, nil)
	c.expect(401, "POST", "/auth/sign-in", "", map[string]string{"email": "ana@example.com", "password": "password-1"})
	c.expect(200, "POST", "/auth/sign-in", "", map[string]string{"email": "ana@example.com", "password": "password-2"})
	c.expect(401, "POST", "/auth/password", "", reset("ana@example.com", code, "password-3"))
}

func TestPasswordResetCodeRunsOut(t *testing.T) {
	c, pool, mail := setupResets(t)
	ctx := context.Background()
	signUp(c, "ana@example.com")
	ask := func(want int) string {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE deletion_codes SET sent_at = now() - interval '2 minutes'`); err != nil {
			t.Fatal(err)
		}
		// Clears the per-address limit only, so the per-account one is what's tested.
		if _, err := pool.Exec(ctx, `DELETE FROM rate_limits WHERE key LIKE 'attempts:%'`); err != nil {
			t.Fatal(err)
		}
		c.expect(want, "POST", "/auth/password/code", "", map[string]string{"email": "ana@example.com"})
		_, code := mail.last()
		return code
	}

	code := ask(204)
	for range deletionCodeMaxAttempts {
		c.expect(401, "POST", "/auth/password", "", reset("ana@example.com", wrongCode(code), "password-2"))
	}
	c.expect(401, "POST", "/auth/password", "", reset("ana@example.com", code, "password-2"))

	code = ask(204)
	if _, err := pool.Exec(ctx, `UPDATE deletion_codes SET expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	c.expect(401, "POST", "/auth/password", "", reset("ana@example.com", code, "password-2"))

	for range 3 {
		ask(204)
	}
	ask(429)
	c.expect(200, "POST", "/auth/sign-in", "", map[string]string{"email": "ana@example.com", "password": "password-1"})
}

func TestPasswordResetIsOnlyForPasswordAccounts(t *testing.T) {
	c, _, f := setupProviders(t)
	token := appleAccount(c, f, "a-1", "x1@privaterelay.appleid.com")
	for _, email := range []string{"x1@privaterelay.appleid.com", "nobody@example.com"} {
		c.expect(204, "POST", "/auth/password/code", "", map[string]string{"email": email})
	}
	if email, _ := f.mail.last(); email != "" {
		t.Fatalf("a reset code went to %q", email)
	}
	c.expect(400, "POST", "/auth/password/code", "", map[string]string{"email": "not-an-email"})

	// A live deletion code must not give an Apple account a password.
	c.expect(204, "POST", "/auth/account/code", token, nil)
	_, code := f.mail.last()
	c.expect(401, "POST", "/auth/password", "", reset("x1@privaterelay.appleid.com", code, "password-2"))
}

func TestPasswordResetNeedsAMailServer(t *testing.T) {
	c, _ := setup(t)
	signUp(c, "ana@example.com")
	for _, email := range []string{"ana@example.com", "nobody@example.com"} {
		c.expect(503, "POST", "/auth/password/code", "", map[string]string{"email": email})
	}
}
