package api

import (
	"context"
	"testing"
)

func TestSignUpNeedsTheEmailedCode(t *testing.T) {
	c, pool, mail := setupResets(t)
	ctx := context.Background()
	account := func(code string) map[string]string { return reset("ana@example.com", code, "password-1") }

	c.expect(401, "POST", "/auth/sign-up", "", account(""))
	c.expect(204, "POST", "/auth/sign-up/code", "", map[string]string{"email": "Ana@Example.com "})
	email, code := mail.last()
	if email != "ana@example.com" || len(code) != openCodeDigits {
		t.Fatalf("emailed %q to %q", code, email)
	}
	c.expect(429, "POST", "/auth/sign-up/code", "", map[string]string{"email": "ana@example.com"})
	c.expect(401, "POST", "/auth/sign-up", "", account(wrongCode(code)))
	c.expect(401, "POST", "/auth/sign-up", "", reset("sam@example.com", code, "password-1"))
	session := c.expect(201, "POST", "/auth/sign-up", "", account(code))
	c.expect(200, "GET", "/household", session["token"].(string), nil)
	c.expect(409, "POST", "/auth/sign-up", "", account(code))
	c.expect(409, "POST", "/auth/sign-up/code", "", map[string]string{"email": "ana@example.com"})

	c.expect(204, "POST", "/auth/sign-up/code", "", map[string]string{"email": "sam@example.com"})
	_, code = mail.last()
	for range deletionCodeMaxAttempts {
		c.expect(401, "POST", "/auth/sign-up", "", reset("sam@example.com", wrongCode(code), "password-1"))
	}
	c.expect(401, "POST", "/auth/sign-up", "", reset("sam@example.com", code, "password-1"))
	if _, err := pool.Exec(ctx, `UPDATE sign_up_codes SET attempts = 0, expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	c.expect(401, "POST", "/auth/sign-up", "", reset("sam@example.com", code, "password-1"))
}

func TestSignUpCodeNeedsAMailServer(t *testing.T) {
	c, _ := setup(t)
	c.expect(503, "POST", "/auth/sign-up/code", "", map[string]string{"email": "ana@example.com"})
}
