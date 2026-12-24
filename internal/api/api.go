package api

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"rossi99/stor/internal/backup"
	"rossi99/stor/internal/store"
)

const sessionTTL = 30 * 24 * time.Hour

type Server struct {
	pool *pgxpool.Pool
	q    *store.Queries
	// attempts limits password and invite-code guesses per client address; joins, per account.
	attempts, joins *limiter
	// codes limits sign-up and reset codes per email or account, which bounds how many guesses anyone can buy.
	codes *limiter
	// providers verifies Apple and Google ID tokens, keyed by provider; one not configured is absent.
	providers map[string]*verifier
	apple     *appleRevoker
	// mail is nil when there is no way to send email.
	mail mailer
	// alert emails whoever runs the server, limited by alerts. It is nil when there is nobody to email.
	alert          func(ctx context.Context, subject, text string) error
	alerts         *limiter
	clientIPHeader string
	cronSecret     string
	backups        backup.Blob
}

// Config turns on Apple and Google sign-in; Apple deletions also revoke the grant when AppleKey is set.
type Config struct {
	GoogleClientID                         string
	AppleBundleID, AppleTeamID, AppleKeyID string
	AppleKey                               *ecdsa.PrivateKey
	// Mail sends one-time codes. LogMail writes them to the log instead, for development only.
	Mail    *SMTP
	LogMail bool
	// AlertEmail is told, through Mail, when backups fail or stop.
	AlertEmail string
	// ClientIPHeader names the header the host's proxy sets to the caller's address. Leave it empty without
	// a proxy: a caller could set the header themselves and dodge the rate limits.
	ClientIPHeader string
	// CronSecret lets the host start the nightly upkeep; empty turns it off.
	CronSecret string
	Backups    backup.Blob
	// Tests point these at a fake provider and capture emailed codes.
	googleKeysURL, appleURL string
	mailer                  mailer
	alert                   func(ctx context.Context, subject, text string) error
}

func New(pool *pgxpool.Pool, cfg Config) http.Handler {
	s := &Server{pool: pool, q: store.New(pool), providers: map[string]*verifier{},
		clientIPHeader: cfg.ClientIPHeader, cronSecret: cfg.CronSecret, backups: cfg.Backups}
	s.attempts = &limiter{q: s.q, name: "attempts", burst: 20, every: 30 * time.Second}
	s.joins = &limiter{q: s.q, name: "joins", burst: 5, every: 10 * time.Minute}
	s.codes = &limiter{q: s.q, name: "codes", burst: 5, every: time.Hour}
	s.alerts = &limiter{q: s.q, name: "alerts", burst: 1, every: 12 * time.Hour}
	s.alert = cfg.alert
	if cfg.Mail != nil && cfg.AlertEmail != "" {
		s.alert = func(ctx context.Context, subject, text string) error {
			return cfg.Mail.send(ctx, cfg.AlertEmail, subject, text)
		}
	}
	switch {
	case cfg.mailer != nil:
		s.mail = cfg.mailer
	case cfg.Mail != nil:
		s.mail = *cfg.Mail
	case cfg.LogMail:
		s.mail = logMailer{}
	}
	client := &http.Client{Timeout: 10 * time.Second}
	if cfg.GoogleClientID != "" {
		s.providers["google"] = &verifier{keysURL: cmp.Or(cfg.googleKeysURL, "https://www.googleapis.com/oauth2/v3/certs"),
			issuers: []string{"accounts.google.com", "https://accounts.google.com"}, audience: cfg.GoogleClientID, client: client}
	}
	if cfg.AppleBundleID != "" {
		base := cmp.Or(cfg.appleURL, appleURL)
		s.providers["apple"] = &verifier{keysURL: base + "/auth/keys", issuers: []string{appleURL}, audience: cfg.AppleBundleID, client: client}
		if cfg.AppleKey != nil {
			s.apple = &appleRevoker{baseURL: base, clientID: cfg.AppleBundleID, teamID: cfg.AppleTeamID, keyID: cfg.AppleKeyID, key: cfg.AppleKey, client: client}
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /healthz/backup", s.backupHealth)
	mux.HandleFunc("GET /internal/upkeep", s.upkeep)
	mux.HandleFunc("POST /auth/sign-up", s.limited(s.signUp))
	mux.HandleFunc("POST /auth/sign-up/code", s.limited(s.requestSignUpCode))
	mux.HandleFunc("POST /auth/sign-in", s.limited(s.signIn))
	mux.HandleFunc("POST /auth/provider", s.limited(s.providerSignIn))
	mux.HandleFunc("POST /auth/email", s.limited(s.lookUpEmail))
	mux.HandleFunc("POST /auth/password/code", s.limited(s.requestPasswordReset))
	mux.HandleFunc("POST /auth/password", s.limited(s.resetPassword))
	mux.HandleFunc("POST /auth/account/code", s.limited(s.authed(s.requestDeletionCode)))
	mux.HandleFunc("DELETE /auth/account", s.limited(s.authed(s.deleteAccount)))
	mux.HandleFunc("POST /auth/sign-out", s.signOut)
	mux.HandleFunc("GET /auth/session", s.session)
	mux.HandleFunc("GET /household", s.watchingBackups(s.authed(s.household)))
	mux.HandleFunc("POST /transactions", s.authed(s.addTransaction))
	mux.HandleFunc("DELETE /transactions/{id}", s.authed(s.deleteTransaction))
	mux.HandleFunc("PUT /household/contributions", s.authed(s.setContributions))
	mux.HandleFunc("POST /goals", s.authed(s.createGoal))
	mux.HandleFunc("PUT /goals/{id}", s.authed(s.replaceGoal))
	mux.HandleFunc("DELETE /goals/{id}", s.authed(s.deleteGoal))
	mux.HandleFunc("PUT /goals/{id}/monthly", s.authed(s.setGoalMonthly))
	mux.HandleFunc("PUT /household/linked-accounts", s.authed(s.setLinkedAccounts))
	mux.HandleFunc("PUT /household/top-up-day", s.authed(s.setTopUpDay))
	mux.HandleFunc("PUT /household/size", s.authed(ownerOnly(s.setHouseholdSize)))
	mux.HandleFunc("POST /household/setup-complete", s.authed(s.completeSetup))
	mux.HandleFunc("PUT /household/members", s.authed(s.setMembers))
	mux.HandleFunc("POST /household/invites", s.authed(ownerOnly(s.createInvite)))
	mux.HandleFunc("POST /household/join", s.limited(s.authed(s.joinHousehold)))
	mux.HandleFunc("PUT /household/budget", s.authed(s.setBudget))
	mux.HandleFunc("PUT /bills/{id}", s.authed(s.putBill))
	mux.HandleFunc("DELETE /bills/{id}", s.authed(s.deleteBill))
	mux.HandleFunc("GET /plan", s.authed(s.getPlan))
	mux.HandleFunc("PUT /plan/transfers", s.authed(s.setTransfer))
	return private(mux)
}

// private keeps responses out of every cache: they carry session tokens and household money, and a phone's
// HTTP cache is an ordinary file on disk.
func private(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

const maxMembers = 4

// viewer is the signed-in member; slot is their absolute ledger slot (1 to size), and owner the household owner's.
type viewer struct {
	household pgtype.UUID
	user      pgtype.UUID
	slot      int16
	size      int16
	owner     int16
}

// The other members, in slot order, as the viewer sees them.
var otherLedgers = [maxMembers - 1]string{"partner", "third", "fourth"}

// Ledgers on the wire are relative to the viewer; slot 0 is always the joint pot.
func (v viewer) slotFor(ledger string) (int16, bool) {
	switch ledger {
	case "you":
		return v.slot, true
	case "joint":
		return 0, true
	}
	for i, name := range otherLedgers {
		if name == ledger {
			slot := int16(i) + 1
			if slot >= v.slot {
				slot++
			}
			return slot, slot <= v.size
		}
	}
	return 0, false
}

func (v viewer) ledgerFor(slot int16) string {
	switch {
	case slot == 0:
		return "joint"
	case slot == v.slot:
		return "you"
	case slot < v.slot:
		return otherLedgers[slot-1]
	}
	return otherLedgers[slot-2]
}

// --- auth ---

type credentials struct{ Email, Password string }

// codedCredentials also carry the code emailed to the address.
type codedCredentials struct {
	credentials
	Code string
}

type authSession struct {
	Email             string `json:"email"`
	HasCompletedSetup bool   `json:"hasCompletedSetup"`
	Token             string `json:"token,omitempty"`
	// Method is "password", "apple" or "google": how the account signs in and re-confirms deletion.
	Method string `json:"method"`
}

func (c *credentials) normalise() bool {
	c.Email = strings.ToLower(strings.TrimSpace(c.Email))
	return len(c.Email) <= 254 && strings.Count(c.Email, "@") == 1 &&
		!strings.HasPrefix(c.Email, "@") && !strings.HasSuffix(c.Email, "@")
}

// lookUpEmail tells the app whether to ask for a password or a new one, or to send the user to Apple or Google.
// It reveals only what a sign-up code's 409 already does, plus the sign-in method.
func (s *Server) lookUpEmail(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if !decode(w, r, &c) {
		return
	}
	if !c.normalise() {
		fail(w, http.StatusBadRequest, "invalid email")
		return
	}
	method, err := s.q.GetSignInMethod(r.Context(), c.Email)
	if errors.Is(err, pgx.ErrNoRows) {
		method = "none"
	} else if err != nil {
		internal(w, r, err)
		return
	}
	reply(w, http.StatusOK, map[string]string{"method": method})
}

func (s *Server) signUp(w http.ResponseWriter, r *http.Request) {
	var c codedCredentials
	if !decode(w, r, &c) {
		return
	}
	if !c.normalise() || !validPassword(c.Password) {
		fail(w, http.StatusBadRequest, "invalid email or password")
		return
	}
	ok, err := s.checkSignUpCode(r.Context(), c.Email, c.Code)
	if err != nil {
		internal(w, r, err)
		return
	}
	if !ok {
		fail(w, http.StatusUnauthorized, "invalid or expired code")
		return
	}
	hash, err := hashPassword(c.Password)
	if err != nil {
		internal(w, r, err)
		return
	}
	token, err := s.createAccount(r.Context(), c.Email, pgtype.Text{String: hash, Valid: true}, nil)
	if emailTaken(err) {
		fail(w, http.StatusConflict, "email taken")
		return
	}
	if err != nil {
		internal(w, r, err)
		return
	}
	reply(w, http.StatusCreated, authSession{Email: c.Email, Token: token, Method: "password"})
}

// createAccount makes a user in a new two-seat household and signs them in; Apple and Google users have no hash.
func (s *Server) createAccount(ctx context.Context, email string, hash pgtype.Text, id *store.CreateIdentityParams) (string, error) {
	var token string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		userID, err := q.CreateUser(ctx, store.CreateUserParams{Email: email, PasswordHash: hash})
		if err != nil {
			return err
		}
		if id != nil {
			id.UserID = userID
			if err := q.CreateIdentity(ctx, *id); err != nil {
				return err
			}
		}
		household, err := q.CreateHousehold(ctx)
		if err != nil {
			return err
		}
		if err := q.CreateMember(ctx, store.CreateMemberParams{HouseholdID: household, Slot: 1, UserID: userID}); err != nil {
			return err
		}
		if err := q.CreateMember(ctx, store.CreateMemberParams{HouseholdID: household, Slot: 2}); err != nil {
			return err
		}
		token, err = newSession(ctx, q, userID)
		return err
	})
	return token, err
}

func emailTaken(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "users_email_key"
}

func (s *Server) signIn(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if !decode(w, r, &c) {
		return
	}
	c.normalise()
	user, err := s.q.GetUserByEmail(r.Context(), c.Email)
	// Apple and Google accounts have a NULL hash, which never verifies.
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !verifyPassword(c.Password, user.PasswordHash.String)) {
		fail(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	if err != nil {
		internal(w, r, err)
		return
	}
	s.openSession(w, r, user.ID, authSession{Email: c.Email, Method: "password"})
}

// providerSignIn signs in with an Apple or Google ID token, creating the account on first use.
// An email that already has an account gets 409: two sign-in methods on one account would make either of them enough to take it over.
func (s *Server) providerSignIn(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider string `json:"provider"`
		IDToken  string `json:"idToken"`
	}
	if !decode(w, r, &body) {
		return
	}
	id, ok := s.verifyIdentity(w, r, body.Provider, body.IDToken)
	if !ok {
		return
	}
	user, err := s.q.GetUserByIdentity(r.Context(), store.GetUserByIdentityParams{Provider: body.Provider, Subject: id.subject})
	if err == nil {
		s.openSession(w, r, user.ID, authSession{Email: user.Email, Method: body.Provider})
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		internal(w, r, err)
		return
	}
	if id.email == "" || !id.emailVerified {
		fail(w, http.StatusBadRequest, "verified email required")
		return
	}
	token, err := s.createAccount(r.Context(), id.email, pgtype.Text{}, &store.CreateIdentityParams{Provider: body.Provider, Subject: id.subject})
	if emailTaken(err) {
		fail(w, http.StatusConflict, "email registered")
		return
	}
	if err != nil {
		internal(w, r, err)
		return
	}
	reply(w, http.StatusCreated, authSession{Email: id.email, Token: token, Method: body.Provider})
}

// verifyIdentity writes the error response itself when the token can't be trusted.
func (s *Server) verifyIdentity(w http.ResponseWriter, r *http.Request, provider, token string) (identity, bool) {
	v, ok := s.providers[provider]
	if !ok {
		fail(w, http.StatusBadRequest, "unsupported provider")
		return identity{}, false
	}
	id, err := v.verify(r.Context(), token)
	if errors.Is(err, errInvalidToken) {
		fail(w, http.StatusUnauthorized, "invalid credentials")
		return identity{}, false
	}
	if err != nil {
		internal(w, r, err)
		return identity{}, false
	}
	return id, true
}

// openSession replies with a new session for an existing user.
func (s *Server) openSession(w http.ResponseWriter, r *http.Request, userID pgtype.UUID, session authSession) {
	member, err := s.q.GetMemberByUser(r.Context(), userID)
	if err != nil {
		internal(w, r, err)
		return
	}
	session.HasCompletedSetup = member.SetupComplete
	session.Token, err = newSession(r.Context(), s.q, userID)
	if err != nil {
		internal(w, r, err)
		return
	}
	reply(w, http.StatusOK, session)
}

func newSession(ctx context.Context, q *store.Queries, userID pgtype.UUID) (string, error) {
	raw := make([]byte, 32)
	rand.Read(raw)
	token := base64.RawURLEncoding.EncodeToString(raw)
	hash := sha256.Sum256([]byte(token))
	return token, q.CreateSession(ctx, store.CreateSessionParams{
		TokenHash: hash[:],
		UserID:    userID,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(sessionTTL), Valid: true},
	})
}

// Revoking is idempotent: an unknown or expired token is already signed out.
func (s *Server) signOut(w http.ResponseWriter, r *http.Request) {
	hash, ok := bearerHash(r)
	if !ok {
		fail(w, http.StatusUnauthorized, "missing token")
		return
	}
	if err := s.q.DeleteSession(r.Context(), hash); err != nil {
		internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// session lets a relaunched app check its stored token without signing in again.
func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	hash, ok := bearerHash(r)
	if !ok {
		fail(w, http.StatusUnauthorized, "missing token")
		return
	}
	u, err := s.q.GetSessionUser(r.Context(), hash)
	if errors.Is(err, pgx.ErrNoRows) {
		fail(w, http.StatusUnauthorized, "invalid or expired token")
		return
	}
	if err != nil {
		internal(w, r, err)
		return
	}
	reply(w, http.StatusOK, authSession{Email: u.Email, HasCompletedSetup: u.SetupComplete, Method: u.Method})
}

// deleteAccount removes the signed-in user after re-checking their password, or for an Apple or Google account the code emailed to them. Alone in the household,
// the whole household goes; otherwise their personal bills, spending, name and pay go and the seat reopens.
func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request, v viewer) {
	var body struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if !decode(w, r, &body) {
		return
	}
	creds, err := s.q.GetCredentials(r.Context(), v.user)
	if err != nil {
		internal(w, r, err)
		return
	}
	if creds.PasswordHash.Valid && !verifyPassword(body.Password, creds.PasswordHash.String) {
		fail(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	if !creds.PasswordHash.Valid {
		ok, err := s.checkDeletionCode(r.Context(), v.user, body.Code)
		if err != nil {
			internal(w, r, err)
			return
		}
		if !ok {
			fail(w, http.StatusUnauthorized, "invalid credentials")
			return
		}
	}
	err = pgx.BeginFunc(r.Context(), s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		ctx := r.Context()
		if err := q.LockHousehold(ctx, v.household); err != nil {
			return err
		}
		others, err := q.OtherAccountsInHousehold(ctx, store.OtherAccountsInHouseholdParams{HouseholdID: v.household, Slot: v.slot})
		if err != nil {
			return err
		}
		if !others {
			if err := q.DeleteHousehold(ctx, v.household); err != nil {
				return err
			}
			return q.DeleteUser(ctx, v.user)
		}
		if err := q.DeletePersonalBills(ctx, store.DeletePersonalBillsParams{HouseholdID: v.household, Slot: v.slot}); err != nil {
			return err
		}
		if err := q.DeletePersonalTransactions(ctx, store.DeletePersonalTransactionsParams{HouseholdID: v.household, Slot: v.slot}); err != nil {
			return err
		}
		if err := q.ForgetActorName(ctx, store.ForgetActorNameParams{HouseholdID: v.household, Slot: v.slot}); err != nil {
			return err
		}
		if err := q.ReleaseSeat(ctx, store.ReleaseSeatParams{HouseholdID: v.household, Slot: v.slot}); err != nil {
			return err
		}
		if err := handOver(ctx, q, v); err != nil {
			return err
		}
		return q.DeleteUser(ctx, v.user)
	})
	if err != nil {
		internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handOver keeps the household working once v's seat is released. A departing owner passes on the household, their
// unused invite stops working, and the payday checklist restarts because every transfer now goes through a new account.
func handOver(ctx context.Context, q *store.Queries, v viewer) error {
	thisMonth, _ := planMonth("")
	month := pgtype.Date{Time: thisMonth, Valid: true}
	passed, err := q.PassOnOwnership(ctx, store.PassOnOwnershipParams{HouseholdID: v.household, Slot: v.slot})
	if err != nil {
		return err
	}
	if passed == 0 {
		// Whoever takes the seat next shouldn't find their own transfers already ticked.
		return q.ClearTicksForKeysFrom(ctx, store.ClearTicksForKeysFromParams{
			HouseholdID: v.household, Month: month, Keys: []string{payKey(v.slot), cashKey(v.slot)},
		})
	}
	if err := q.DeleteInvite(ctx, v.household); err != nil {
		return err
	}
	return q.ClearTicksFrom(ctx, store.ClearTicksFromParams{HouseholdID: v.household, Month: month})
}

func bearerHash(r *http.Request) ([]byte, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return nil, false
	}
	hash := sha256.Sum256([]byte(token))
	return hash[:], true
}

func (s *Server) authed(next func(http.ResponseWriter, *http.Request, viewer)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hash, ok := bearerHash(r)
		if !ok {
			fail(w, http.StatusUnauthorized, "missing token")
			return
		}
		m, err := s.q.GetSessionMember(r.Context(), hash)
		if errors.Is(err, pgx.ErrNoRows) {
			fail(w, http.StatusUnauthorized, "invalid or expired token")
			return
		}
		if err != nil {
			internal(w, r, err)
			return
		}
		next(w, r, viewer{household: m.HouseholdID, user: m.UserID, slot: m.Slot, size: m.Size, owner: m.OwnerSlot})
	}
}

// ownerOnly guards who gets into the household: a new member sees the joint bills and everyone's pay.
func ownerOnly(next func(http.ResponseWriter, *http.Request, viewer)) func(http.ResponseWriter, *http.Request, viewer) {
	return func(w http.ResponseWriter, r *http.Request, v viewer) {
		if v.slot != v.owner {
			fail(w, http.StatusForbidden, "only the household's owner can do this")
			return
		}
		next(w, r, v)
	}
}

// --- household ---

type member struct {
	Ledger       string  `json:"ledger"`
	Name         string  `json:"name"`
	Initials     string  `json:"initials"`
	Role         string  `json:"role"`
	NetPay       float64 `json:"netPay"`
	Contribution float64 `json:"contribution"`
	HasAccount   bool    `json:"hasAccount"`
}

type ledgerSummary struct {
	Ledger     string  `json:"ledger"`
	Available  float64 `json:"available"`
	Spent      float64 `json:"spent"`
	Committed  float64 `json:"committed"`
	Unbudgeted float64 `json:"unbudgeted"`
	Envelopes  []any   `json:"envelopes"` // always empty: the plan's spending pots are the envelopes
}

type transaction struct {
	ID           string    `json:"id"`
	Date         time.Time `json:"date"`
	Title        string    `json:"title"`
	Category     string    `json:"category"`
	Amount       float64   `json:"amount"`
	Actor        *string   `json:"actor"`
	ActorName    *string   `json:"actorName"`
	Ledger       string    `json:"ledger"`
	Tag          string    `json:"tag"`
	SplitPercent *int      `json:"splitPercent"`
	Monogram     string    `json:"monogram"`
}

type goal struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Saved   float64 `json:"saved"`
	Target  float64 `json:"target"`
	Monthly float64 `json:"monthly"`
	Note    string  `json:"note"`
	BillID  *string `json:"billId"` // the savings pot funding it, which then sets Monthly
}

// averageSharedOutgoings, emergencyFund and netWorth are omitted until there is data behind them.
type snapshot struct {
	Name             string          `json:"name"`
	Members          []member        `json:"members"`
	TopUpDay         int32           `json:"topUpDay"`
	Ledgers          []ledgerSummary `json:"ledgers"`
	Transactions     []transaction   `json:"transactions"`
	Goals            []goal          `json:"goals"`
	AccountGroups    []any           `json:"accountGroups"`
	Recaps           []any           `json:"recaps"`
	Payslips         []any           `json:"payslips"`
	Alerts           []any           `json:"alerts"`
	LinkableAccounts []any           `json:"linkableAccounts"`
	LinkedAccountIDs []string        `json:"linkedAccountIDs"`
}

func (s *Server) household(w http.ResponseWriter, r *http.Request, v viewer) {
	ctx := r.Context()
	topUpDay, err := s.q.GetTopUpDay(ctx, v.household)
	if err != nil {
		internal(w, r, err)
		return
	}
	snap := snapshot{
		TopUpDay: topUpDay,
		Members:  []member{}, Transactions: []transaction{}, Goals: []goal{},
		AccountGroups: []any{}, Recaps: []any{}, Payslips: []any{},
		Alerts: []any{}, LinkableAccounts: []any{}, LinkedAccountIDs: []string{},
	}

	members, err := s.q.ListMembers(ctx, v.household)
	if err != nil {
		internal(w, r, err)
		return
	}
	// The viewer first, then everyone else in slot order.
	for _, m := range members {
		out := member{
			Ledger: v.ledgerFor(m.Slot), Name: m.Name, Initials: initials(m.Name), NetPay: pounds(m.NetPayPence),
			Contribution: pounds(m.ContributionPence), HasAccount: m.HasAccount,
		}
		switch {
		case m.Slot == v.owner:
			out.Role = "owner"
		case m.HasAccount:
			out.Role = "member"
		}
		if m.Slot == v.slot {
			snap.Members = append([]member{out}, snap.Members...)
		} else {
			snap.Members = append(snap.Members, out)
		}
	}

	month, _ := planMonth("")
	spent, err := s.q.SpentByLedger(ctx, store.SpentByLedgerParams{
		HouseholdID: v.household,
		Since:       pgtype.Timestamptz{Time: month, Valid: true},
	})
	if err != nil {
		internal(w, r, err)
		return
	}
	spentBySlot := map[int16]int64{}
	for _, row := range spent {
		spentBySlot[row.LedgerSlot] = row.SpentPence
	}
	slots := []int16{v.slot, 0}
	for slot := int16(1); slot <= v.size; slot++ {
		if slot != v.slot {
			slots = append(slots, slot)
		}
	}
	for _, slot := range slots {
		snap.Ledgers = append(snap.Ledgers, ledgerSummary{Ledger: v.ledgerFor(slot), Spent: pounds(spentBySlot[slot]), Envelopes: []any{}})
	}

	txns, err := s.q.ListVisibleTransactions(ctx, store.ListVisibleTransactionsParams{HouseholdID: v.household, ViewerSlot: v.slot})
	if err != nil {
		internal(w, r, err)
		return
	}
	for _, t := range txns {
		out := transaction{
			ID: t.ID, Date: t.OccurredAt.Time.UTC().Truncate(time.Second), Title: t.Title, Category: t.Category,
			Amount: pounds(t.AmountPence), Ledger: v.ledgerFor(t.LedgerSlot), Tag: t.Tag, Monogram: t.Monogram,
		}
		if t.ActorSlot.Valid {
			actor := v.ledgerFor(t.ActorSlot.Int16)
			out.Actor = &actor
		}
		if t.ActorName.Valid {
			out.ActorName = &t.ActorName.String
		}
		if t.SplitPercent.Valid {
			split := int(t.SplitPercent.Int32)
			out.SplitPercent = &split
		}
		snap.Transactions = append(snap.Transactions, out)
	}

	goals, err := s.q.ListGoals(ctx, v.household)
	if err != nil {
		internal(w, r, err)
		return
	}
	for _, g := range goals {
		out := goal{
			ID: g.ID, Name: g.Name, Saved: pounds(g.SavedPence), Target: pounds(g.TargetPence),
			Monthly: pounds(g.MonthlyPence), Note: g.Note,
		}
		if g.BillID.Valid {
			out.BillID = &g.BillID.String
			out.Monthly = pounds(perMonth(planBill{Amount: g.BillAmountPence.Int64, Frequency: g.BillFrequency.String, Months: g.BillMonths}))
		}
		snap.Goals = append(snap.Goals, out)
	}
	reply(w, http.StatusOK, snap)
}

// --- writes ---

// maxTransactions keeps one household from storing without limit; it is over 13 a day for four years.
const maxTransactions = 20_000

// validYear bounds dates to ones that survive JSON, which can't carry a year past 9999.
func validYear(t time.Time) bool {
	year := t.UTC().Year()
	return year >= 2000 && year < 2100
}

func validText(s string, limit int) bool { return s != "" && utf8.RuneCountInString(s) <= limit }

// addTransaction records joint spending, the viewer's own, or that of a member who has no account to record it with.
func (s *Server) addTransaction(w http.ResponseWriter, r *http.Request, v viewer) {
	var t transaction
	if !decode(w, r, &t) {
		return
	}
	ledger, ledgerOK := v.slotFor(t.Ledger)
	amount, amountOK := pence(t.Amount)
	if t.ID == "" || len(t.ID) > 64 || !validYear(t.Date) || !validText(t.Title, 200) || !validText(t.Category, 100) ||
		!validText(t.Monogram, 16) || utf8.RuneCountInString(t.Tag) > 100 || (t.ActorName != nil && utf8.RuneCountInString(*t.ActorName) > 100) ||
		!ledgerOK || !amountOK || amount == 0 || (t.SplitPercent != nil && (*t.SplitPercent < 0 || *t.SplitPercent > 100)) {
		fail(w, http.StatusBadRequest, "invalid transaction")
		return
	}
	params := store.InsertTransactionParams{
		HouseholdID: v.household, ID: t.ID, OccurredAt: pgtype.Timestamptz{Time: t.Date, Valid: true},
		Title: t.Title, Category: t.Category, AmountPence: amount, LedgerSlot: ledger, Tag: t.Tag, Monogram: t.Monogram,
	}
	if t.Actor != nil {
		slot, ok := v.slotFor(*t.Actor)
		if !ok {
			fail(w, http.StatusBadRequest, "invalid actor")
			return
		}
		params.ActorSlot = pgtype.Int2{Int16: slot, Valid: true}
	}
	if t.ActorName != nil {
		params.ActorName = pgtype.Text{String: *t.ActorName, Valid: true}
	}
	if t.SplitPercent != nil {
		params.SplitPercent = pgtype.Int4{Int32: int32(*t.SplitPercent), Valid: true}
	}
	if ledger != 0 && ledger != v.slot {
		taken, err := s.q.SeatHasAccount(r.Context(), store.SeatHasAccountParams{HouseholdID: v.household, Slot: ledger})
		if err != nil {
			internal(w, r, err)
			return
		}
		if taken {
			fail(w, http.StatusForbidden, "only that member can add their own spending")
			return
		}
	}
	existing, err := s.q.CountTransactions(r.Context(), store.CountTransactionsParams{HouseholdID: v.household, ID: t.ID})
	if err != nil {
		internal(w, r, err)
		return
	}
	if !existing.HasID && existing.Total >= maxTransactions {
		fail(w, http.StatusConflict, "too many transactions")
		return
	}
	// A retried POST with the same id is a no-op, not a duplicate row.
	if err := s.q.InsertTransaction(r.Context(), params); err != nil {
		internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteTransaction removes a joint spend or one of the viewer's own.
func (s *Server) deleteTransaction(w http.ResponseWriter, r *http.Request, v viewer) {
	n, err := s.q.DeleteTransaction(r.Context(), store.DeleteTransactionParams{HouseholdID: v.household, ID: r.PathValue("id"), ViewerSlot: v.slot})
	if err != nil {
		internal(w, r, err)
		return
	}
	if n == 0 {
		fail(w, http.StatusNotFound, "no such transaction")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) setContributions(w http.ResponseWriter, r *http.Request, v viewer) {
	var body []struct {
		Ledger string  `json:"ledger"`
		Amount float64 `json:"amount"`
	}
	if !decode(w, r, &body) {
		return
	}
	updates := make([]store.SetContributionParams, 0, len(body))
	for _, c := range body {
		slot, ok := v.slotFor(c.Ledger)
		amount, amountOK := pence(c.Amount)
		if !ok || slot == 0 || !amountOK || amount < 0 {
			fail(w, http.StatusBadRequest, "invalid contribution")
			return
		}
		updates = append(updates, store.SetContributionParams{HouseholdID: v.household, Slot: slot, ContributionPence: amount})
	}
	err := pgx.BeginFunc(r.Context(), s.pool, func(tx pgx.Tx) error {
		for _, u := range updates {
			if err := s.q.WithTx(tx).SetContribution(r.Context(), u); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Any member may name anyone and set their pay, as in a shared budget sheet; pay is visible to the household anyway.
func (s *Server) setMembers(w http.ResponseWriter, r *http.Request, v viewer) {
	var body []struct {
		Ledger string  `json:"ledger"`
		Name   string  `json:"name"`
		NetPay float64 `json:"netPay"`
	}
	if !decode(w, r, &body) {
		return
	}
	updates := make([]store.SetMemberProfileParams, 0, len(body))
	for _, m := range body {
		slot, ok := v.slotFor(m.Ledger)
		pay, payOK := pence(m.NetPay)
		name := strings.TrimSpace(m.Name)
		if !ok || slot == 0 || !payOK || pay < 0 || utf8.RuneCountInString(name) > 60 {
			fail(w, http.StatusBadRequest, "invalid member")
			return
		}
		updates = append(updates, store.SetMemberProfileParams{HouseholdID: v.household, Slot: slot, Name: name, NetPayPence: pay})
	}
	err := pgx.BeginFunc(r.Context(), s.pool, func(tx pgx.Tx) error {
		for _, u := range updates {
			if err := s.q.WithTx(tx).SetMemberProfile(r.Context(), u); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// initials takes the first letter of the first and last names: "Ana María Ruiz" is "AR".
func initials(name string) string {
	words := strings.Fields(name)
	if len(words) == 0 {
		return ""
	}
	first := string([]rune(words[0])[:1])
	if len(words) == 1 {
		return strings.ToUpper(first)
	}
	return strings.ToUpper(first + string([]rune(words[len(words)-1])[:1]))
}

func (s *Server) setGoalMonthly(w http.ResponseWriter, r *http.Request, v viewer) {
	var body struct{ Monthly float64 }
	if !decode(w, r, &body) {
		return
	}
	monthly, ok := pence(body.Monthly)
	if !ok || monthly < 0 {
		fail(w, http.StatusBadRequest, "invalid monthly")
		return
	}
	funded, err := s.q.GoalHasPot(r.Context(), store.GoalHasPotParams{HouseholdID: v.household, ID: r.PathValue("id")})
	if err != nil {
		internal(w, r, err)
		return
	}
	if funded {
		fail(w, http.StatusConflict, "this goal's savings pot sets its monthly amount")
		return
	}
	n, err := s.q.SetGoalMonthly(r.Context(), store.SetGoalMonthlyParams{HouseholdID: v.household, ID: r.PathValue("id"), MonthlyPence: monthly})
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

// shortcut: no bank feed yet, so linkableAccounts is empty and only an empty selection is valid; store ids once accounts exist.
func (s *Server) setLinkedAccounts(w http.ResponseWriter, r *http.Request, v viewer) {
	var body struct{ IDs []string }
	if !decode(w, r, &body) {
		return
	}
	if len(body.IDs) > 0 {
		fail(w, http.StatusBadRequest, "unknown account")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) setTopUpDay(w http.ResponseWriter, r *http.Request, v viewer) {
	var body struct{ Day int32 }
	if !decode(w, r, &body) {
		return
	}
	if body.Day < 1 || body.Day > 28 {
		fail(w, http.StatusBadRequest, "day must be 1 to 28")
		return
	}
	if err := s.q.SetTopUpDay(r.Context(), store.SetTopUpDayParams{ID: v.household, TopUpDay: body.Day}); err != nil {
		internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Growing adds unnamed members; shrinking drops the highest slots, refusing any still in use.
func (s *Server) setHouseholdSize(w http.ResponseWriter, r *http.Request, v viewer) {
	var body struct{ Size int16 }
	if !decode(w, r, &body) {
		return
	}
	if body.Size < 1 || body.Size > maxMembers {
		fail(w, http.StatusBadRequest, "size must be 1 to 4")
		return
	}
	errInUse := errors.New("in use")
	err := pgx.BeginFunc(r.Context(), s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := q.LockHousehold(r.Context(), v.household); err != nil {
			return err
		}
		inUse, err := q.MembersBeyondInUse(r.Context(), store.MembersBeyondInUseParams{HouseholdID: v.household, Size: body.Size})
		if err != nil {
			return err
		}
		if inUse.Bool {
			return errInUse
		}
		if err := q.DeleteMembersBeyond(r.Context(), store.DeleteMembersBeyondParams{HouseholdID: v.household, Size: body.Size}); err != nil {
			return err
		}
		return q.AddMembersUpTo(r.Context(), store.AddMembersUpToParams{HouseholdID: v.household, Size: int32(body.Size)})
	})
	if errors.Is(err, errInUse) {
		fail(w, http.StatusConflict, "a member being removed has an account or spending")
		return
	}
	if err != nil {
		internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) completeSetup(w http.ResponseWriter, r *http.Request, v viewer) {
	if err := s.q.CompleteSetup(r.Context(), v.household); err != nil {
		internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- helpers ---

func pounds(p int64) float64 { return float64(p) / 100 }

// pence rejects NaN, infinities and amounts beyond £10bn.
func pence(f float64) (int64, bool) {
	if math.IsNaN(f) || math.Abs(f) >= 1e10 {
		return 0, false
	}
	return int64(math.Round(f * 100)), true
}

func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(dst); err != nil {
		fail(w, http.StatusBadRequest, "invalid JSON")
		return false
	}
	return true
}

func reply(w http.ResponseWriter, status int, body any) {
	// Encoded first, so a value JSON can't carry is an error rather than an empty 200.
	data, err := json.Marshal(body)
	if err != nil {
		slog.Error("encoding reply", "err", err)
		status, data = http.StatusInternalServerError, []byte(`{"error":"internal error"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(data)
}

func fail(w http.ResponseWriter, status int, msg string) {
	reply(w, status, map[string]string{"error": msg})
}

// internal logs the route rather than the path, because bill ids are made from their names.
func internal(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("request failed", "route", r.Pattern, "err", err)
	fail(w, http.StatusInternalServerError, "internal error")
}
