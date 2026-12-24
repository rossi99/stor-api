package api

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// codeEmail is the wording around an emailed one-time code.
type codeEmail struct{ subject, purpose, warning string }

var (
	deletionEmail = codeEmail{"Your Stór deletion code", "delete your Stór account",
		"If this wasn't you, ignore this email and check who can use your Apple or Google account."}
	signUpEmail = codeEmail{"Your Stór sign-up code", "finish signing up to Stór",
		"If this wasn't you, ignore this email and never share the code. No account has been made."}
	resetEmail = codeEmail{"Your Stór password code", "choose a new Stór password",
		"If this wasn't you, ignore this email and never share the code. Your password hasn't changed."}
)

// mailer sends a one-time code to the account's email address.
type mailer interface {
	sendCode(ctx context.Context, userID pgtype.UUID, email string, about codeEmail, code string) error
}

// logMailer writes the code to the log so the flow can be tried locally. It is only used when asked for.
type logMailer struct{}

func (logMailer) sendCode(_ context.Context, userID pgtype.UUID, _ string, about codeEmail, code string) error {
	slog.Info("emailed code (dev mailer)", "subject", about.subject, "user", fmt.Sprintf("%x", userID.Bytes), "code", code)
	return nil
}

// SMTP is any provider's mail server, reached with STARTTLS (usually port 587).
type SMTP struct {
	Addr, User, Password, From string
	// Tests trust their own certificate.
	tls *tls.Config
}

func (m SMTP) sendCode(ctx context.Context, _ pgtype.UUID, email string, about codeEmail, code string) error {
	return m.send(ctx, email, about.subject, fmt.Sprintf("Your code to %s is %s\r\n\r\nIt expires in 10 minutes.\r\n\r\n%s",
		about.purpose, code, about.warning))
}

func (m SMTP) send(ctx context.Context, email, subject, text string) error {
	host, _, err := net.SplitHostPort(m.Addr)
	if err != nil {
		return fmt.Errorf("smtp address: %w", err)
	}
	from, err := mail.ParseAddress(m.From)
	if err != nil {
		return fmt.Errorf("smtp from: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", m.Addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)

	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	conf := &tls.Config{}
	if m.tls != nil {
		conf = m.tls.Clone()
	}
	conf.ServerName = host
	if err := c.StartTLS(conf); err != nil {
		return err
	}
	if err := c.Auth(smtp.PlainAuth("", m.User, m.Password, host)); err != nil {
		return err
	}
	if err := c.Mail(from.Address); err != nil {
		return err
	}
	if err := c.Rcpt(email); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\n"+
		"MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s\r\n",
		from, &mail.Address{Address: email}, mime.QEncoding.Encode("utf-8", subject), time.Now().UTC().Format(time.RFC1123Z), text)
	if err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}
