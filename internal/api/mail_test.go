package api

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// smtpServer speaks enough SMTP to take one message, and sends back what it was given.
func smtpServer(t *testing.T, startTLS bool) (string, *tls.Config, <-chan string) {
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(certs.Close)
	roots := x509.NewCertPool()
	roots.AddCert(certs.Certificate())
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	got := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { conn.Close() }()
		var log strings.Builder
		in, inData := bufio.NewScanner(conn), false
		say := func(line string) { conn.Write([]byte(line + "\r\n")) }
		say("220 test")
		for in.Scan() {
			line := in.Text()
			log.WriteString(line + "\n")
			switch {
			case inData:
				if line == "." {
					inData = false
					say("250 ok")
				}
			case strings.HasPrefix(line, "EHLO"):
				if startTLS {
					say("250-test\r\n250-STARTTLS\r\n250 AUTH PLAIN")
				} else {
					say("250 AUTH PLAIN")
				}
			case line == "STARTTLS" && startTLS:
				say("220 go")
				conn = tls.Server(conn, &tls.Config{Certificates: certs.TLS.Certificates})
				in = bufio.NewScanner(conn)
			case line == "STARTTLS":
				say("502 no")
			case strings.HasPrefix(line, "AUTH"):
				say("235 ok")
			case line == "DATA":
				inData = true
				say("354 go")
			case line == "QUIT":
				say("221 bye")
				got <- log.String()
				return
			default:
				say("250 ok")
			}
		}
		got <- log.String()
	}()
	return listener.Addr().String(), &tls.Config{RootCAs: roots}, got
}

func TestSMTPSendsTheCode(t *testing.T) {
	addr, conf, got := smtpServer(t, true)
	m := SMTP{Addr: addr, User: "u", Password: "p", From: "Stór <hello@example.com>", tls: conf}
	if err := m.sendCode(context.Background(), pgtype.UUID{}, "ana@example.com", resetEmail, "012345"); err != nil {
		t.Fatal(err)
	}
	log := <-got
	for _, want := range []string{"MAIL FROM:<hello@example.com>", "RCPT TO:<ana@example.com>", "To: <ana@example.com>", "password is 012345", "Subject: =?utf-8?q?Your_St=C3=B3r_password_code?="} {
		if !strings.Contains(log, want) {
			t.Errorf("missing %q in:\n%s", want, log)
		}
	}
}

func TestSMTPNeverSendsWithoutTLS(t *testing.T) {
	addr, conf, got := smtpServer(t, false)
	m := SMTP{Addr: addr, User: "u", Password: "secret", From: "hello@example.com", tls: conf}
	if err := m.sendCode(context.Background(), pgtype.UUID{}, "ana@example.com", resetEmail, "012345"); err == nil {
		t.Fatal("sent without TLS")
	}
	if log := <-got; strings.Contains(log, "AUTH") || strings.Contains(log, "012345") {
		t.Fatalf("leaked before TLS:\n%s", log)
	}
}

func TestDeletionCodeNeedsAMailServer(t *testing.T) {
	c, pool := setup(t)
	token := signUp(c, "ana@example.com")
	if _, err := pool.Exec(context.Background(), `UPDATE users SET password_hash = NULL`); err != nil {
		t.Fatal(err)
	}
	c.expect(503, "POST", "/auth/account/code", token, nil)
}
