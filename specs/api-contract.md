# Stór API contract

What the iOS app's `HTTPBackend` calls. The Swift models under `app/Stor/Models` are the source of truth for field names.

- JSON over HTTPS. Base URL includes any version prefix.
- Dates are ISO 8601 with a timezone and no fractional seconds. Date-only values are sent as 12:00:00Z so the device shows the right day in any timezone. Budget months are `"YYYY-MM"`.
- Money is a JSON number in major units. `Ledger` is `you`, `joint`, `partner`, `third` or `fourth`, relative to the signed-in user: the other members in household order. A household has 1 to 4 members, and only its members' ledgers are valid.
- Authenticated requests send `Authorization: Bearer <token>`.
- `429` means too many sign-in, sign-up, join, password reset or deletion attempts from one address (or joins from one account); wait and retry.
- `401` means bad credentials or an expired token. `409` means the email already has an account on sign-up or Apple/Google sign-in, and a conflict elsewhere (see each endpoint). `403` means only the household's owner, or that member, can do it. `404` on a write means the thing is missing or not yours. Anything else non-2xx shows a generic error.
- Lists are always present, empty when there is nothing. `averageSharedOutgoings`, `emergencyFund` and `netWorth` are omitted or null until known. Other optional fields may be null or absent.

## Endpoints

| Method | Path | Body | Response |
|---|---|---|---|
| POST | `/auth/sign-in` | `{email, password}` | `AuthSession` |
| POST | `/auth/sign-up/code` | `{email}` | 204 |
| POST | `/auth/sign-up` | `{email, code, password}` | `AuthSession` |
| POST | `/auth/provider` | `{provider, idToken}` | 200 or 201 `AuthSession` |
| POST | `/auth/email` | `{email}` | `{method}` |
| POST | `/auth/password/code` | `{email}` | 204 |
| POST | `/auth/password` | `{email, code, password}` | `AuthSession` |
| POST | `/auth/sign-out` | | 204 |
| GET | `/auth/session` | | `AuthSession` without `token` |
| POST | `/auth/account/code` | | 204 |
| DELETE | `/auth/account` | `{password}` or `{code}` | 204 |
| GET | `/household` | | `HouseholdSnapshot` |
| POST | `/transactions` | `Transaction` | 2xx |
| DELETE | `/transactions/{id}` | | 204 |
| PUT | `/household/contributions` | `[{ledger, amount}]` | 2xx |
| PUT | `/household/members` | `[{ledger, name, netPay}]` | 204 |
| PUT | `/household/budget` | `BudgetSettings` | 204 |
| POST | `/household/invites` | | 201 `{code, expiresAt}` |
| POST | `/household/join` | `{code}` | `AuthSession` without `token` |
| PUT | `/goals/{id}/monthly` | `{monthly}` | 2xx |
| POST | `/goals` | `Goal` | 204 |
| PUT | `/goals/{id}` | `Goal` | 204 |
| DELETE | `/goals/{id}` | | 204 |
| PUT | `/bills/{id}` | `Bill` | 204 |
| DELETE | `/bills/{id}` | | 204 |
| GET | `/plan?month=YYYY-MM` | | `BudgetPlan` |
| PUT | `/plan/transfers` | `{month, key, done}` | 204 |
| PUT | `/household/linked-accounts` | `{ids}` | 2xx |
| PUT | `/household/top-up-day` | `{day}` | 2xx |
| PUT | `/household/size` | `{size}` | 2xx |
| POST | `/household/setup-complete` | | 2xx |

`POST /transactions` and `POST /goals` must be idempotent on `id`, which the device generates. `PUT /bills/{id}` creates or replaces, so it is idempotent too.

- `POST /auth/sign-out` revokes the bearer token (only that device's). The app forgets the token before calling it, so a failed revoke leaves the token valid until it expires.
- `POST /auth/email` tells the app what to ask for next: `method` is `none` for an email with no account (ask for a new password), else `password`, `apple` or `google`. `400` for an invalid email. Rate-limited like sign-in.
- `POST /auth/sign-up/code` emails a new 8-digit code to an address with no account, replacing any earlier one. The code expires after 10 minutes or five tries. `400` for an invalid email, `409` if it already has an account, `429` within a minute of the last code or past 5 codes (one more is allowed each hour), `503` while the API has no mail server set.
- `POST /auth/sign-up` needs that code (`401` if wrong or expired), so every password account's email is known to be its owner's. `400` for a password outside 8 to 256 bytes, `409` if the email already has an account.
- `POST /auth/password/code` (signed out) emails a new 8-digit code to a password account, replacing any earlier one. It works once, expires after 10 minutes and is spent by the fifth wrong guess. An email with no account, or an Apple or Google one, also gets 204 but no email. `400` for an invalid email, `429` within a minute of the last code or past 5 codes (one more is allowed each hour), `503` while the API has no mail server set.
- `POST /auth/password` sets a new password (8 to 256 bytes, else `400`) with that code, ends every session the account had and returns a new one. `401` if the code is wrong, expired or already used.
- `POST /auth/account/code` (signed in) emails a new 6-digit code to an Apple or Google account, replacing any earlier one. It works once, expires after 10 minutes and is spent by the fifth wrong guess. `400` for a password account, `429` within a minute of the last code. `503` while the API has no mail server set.
- `POST /auth/provider` takes `provider` `apple` or `google` and the ID token from that provider's sign-in. A known Apple or Google account gets 200. A new one gets 201 with a new household, like sign-up. `409` when the token's email already belongs to any account, because accounts are never linked. `400` for a provider the server has not configured, or a token without a verified email. `401` for a token that does not verify.
- `DELETE /auth/account` re-checks the password (`401` if wrong). An Apple or Google account sends instead the 6-digit `code` emailed to its address by `POST /auth/account/code` (`401` if wrong, expired or already used). For the household's only account it deletes the whole household; otherwise it deletes that member's personal bills and personal-ledger spending, removes their name from joint spending, clears their name, pay and contribution, and frees the seat. If they owned the household, ownership passes to the first remaining member with an account, any unused invite stops working, and this month's payday ticks reset. Every session for the account ends.
- `GET /auth/session` lets a relaunched app check a stored token: 200 with the session, or 401 if it has expired or been revoked.
- `PUT /household/members` sets names and take-home pay for personal ledgers. Any member may set any member's.
- `POST /household/invites` returns an 8-character code like `ABCD-EFGH`, valid for 48 hours and once only; a new invite replaces the household's previous one. `403` unless you are the household's owner. `409` when the household has no empty seat.
- `POST /household/join` ignores case, spaces and dashes in the code. The signed-in user takes the household's first empty seat, and the household sign-up made for them is deleted. `404` for an unknown, used or expired code; `409` when the household is full, it is already theirs, or their own household holds any data or another member.
- `POST /goals` keeps the first version of an `id`, so a retry never undoes a later change. `target` must be above 0. `409` past 100 goals.
- `PUT /goals/{id}` replaces the whole goal, `saved` included. It never creates one: `404` if the goal is gone.
- `Goal.billId` is the savings pot (a bill of kind `saving`) that funds the goal, null or absent when there is none. While it is set, the goal's `monthly` is what that pot averages per month, whatever was sent, and `PUT /goals/{id}/monthly` is `409`. `400` if the bill isn't one of the household's savings pots; `409` if another goal already uses it. Deleting the bill, or changing its kind, returns `billId` to null and `monthly` to the last amount sent.
- `POST /transactions` takes a joint spend, your own, or one for a member who has no account yet; `403` for a member who has. `400` for a date outside 2000 to 2099, or text over its limit (title 200 characters, category, tag and actor name 100, monogram 16). `409` past 20,000 in the household.
- `DELETE /transactions/{id}` removes a joint spend or one of your own. `404` for anything else.
- `PUT /household/size` takes 1 to 4, and is `403` unless you are the household's owner. Growing adds unnamed members; shrinking removes the last members and returns `409` if any of them has an account, spending or personal bills recorded.
- `PUT /bills/{id}`: `paidFrom` is `joint` or `you`, so personal bills are only ever your own; `404` when the id is another member's personal bill. `409` when a joint bill would become personal (delete it and add a new one instead), or a new bill would pass the household's 500. Personal bills ignore `group`, `kind` and `category` (they come back as `""`, `bill`, `discretionary`). `months` is only allowed on a monthly bill.
- `PUT /plan/transfers` takes a `key` from the plan (`pay:`, `pot:`, `investing:` or `cash:` followed by its name) and ticks a payday transfer (`done: true`) or unticks it for that budget month. Ticks are shared by the household.

## Types

```
AuthSession { email, hasCompletedSetup, token, method }   // method: password | apple | google

HouseholdSnapshot {
  name, members: [HouseholdMember], topUpDay, averageSharedOutgoings?,
  ledgers: [LedgerSummary], transactions: [Transaction], goals: [Goal],
  emergencyFund?: { months, note }, netWorth?: NetWorth,
  accountGroups: [AccountGroup], recaps: [MonthRecap], payslips: [Payslip],
  alerts: [AlertItem], linkableAccounts: [BankAccount], linkedAccountIDs: [id]
}

HouseholdMember { ledger, name, initials, role, netPay, contribution, hasAccount }
LedgerSummary   { ledger, available, spent, committed, unbudgeted, envelopes: [Envelope] }
Envelope        { name, spent, budget, detail, pace, threeMonthAverage? }
Transaction     { id, date, title, category, amount, actor?, actorName?, ledger, tag, splitPercent?, monogram }
Goal            { id, name, saved, target, monthly, note, billId? }
NetWorth        { current, monthlyChange, series: { "1M"|"6M"|"1Y"|"All": [{ date, value }] } }
AccountGroup    { id, name, ledger?, accounts: [{ id, name, kind, value }] }
MonthRecap      { month, year, total, budget, income, saved, takeaway,
                  categories: [{ name, amount, delta }] }
Payslip         { id, ledger, name, gross, tax, nationalInsurance, received, expected, note }
AlertItem       { id, kind, date, title, body, tone, isHighlighted }
BankAccount     { id, name, owner, ledger, initial }

BudgetSettings  { essentialPct, discretionaryPct, savingPct, loanAllocation, cashCap? }
Bill            { id, name, group, kind, category, amount, frequency, months: [1-12],
                  paidFrom, dueDay?, meta, isEstimated, thisMonth }
BudgetPlan {
  month, hub, settings: BudgetSettings,
  income, loanRepayments, loanOverpay, fixedInvesting, addInvesting, billsAndPots, cashEach, stays,
  bills: [Bill], groups: [{ name, amount }],
  transfers: [{ key, kind, ledger?, group?, amount, done }],
  split: [{ category, allocated, actual, using, status }],
  biggest: [{ id, name, group, amount }],
  cashAccounts: [{ ledger, allowance, personalBills, left }],
  forecast: [{ month, bills, potsAndSavings, addInvesting, cashEach, extraBills: [name], isShort }]
}
```

- `LedgerSummary.available` is money in besides contributions: carry-over for `joint`, the allowance for `you` and `partner`. The app adds contributions to the joint figure itself.
- `envelopes` is always empty. The plan's joint bills of kind `pot` are the envelopes, measured against joint spending whose `category` is the pot's name.
- `AccountGroup.ledger` is null for liabilities, whose values are negative.
- `recaps` are oldest first. `AlertItem.kind` is `envelope`, `payslip`, `jointPot` or `goal`; `tone` is `attention` or `positive`.
- A new household returns two members with empty `name` and `initials`, and the app shows "You" and "Partner". `members` lists the signed-in user first; `ledgers` is `you`, `joint`, then the others. `initials` come from the first and last names. `hasAccount` is false for a seat nobody has claimed. `role` is `owner`, `member`, or empty for an unclaimed seat: the owner alone invites people and sets the household size. The server must omit every other member's personal-ledger transactions from a member's response.

## The budget plan

The plan reproduces the household's budget sheet. All of it is worked out by the server; the app renders it.

- `Bill.kind` is `bill`, `pot` (a spending pot topped up monthly), `loan`, `saving` (a savings pot) or `investment`. `category` is `essential`, `discretionary` or `saving`. `frequency` is `monthly`, `weekly`, `quarterly` or `yearly`. `group` is the pot the money goes to.
- `thisMonth`: a bill with `months` lands in full in those months only; otherwise monthly × 1, weekly × 4, quarterly ÷ 3, yearly ÷ 12, to the penny. It is ignored on write.
- `settings.cashCap` null means uncapped. Percentages are whole numbers summing to 100.
- A seat with no account, name or pay is left out of the plan, so it gets no share of the cash.
- Only joint bills count below. `loanOverpay` = what the loan allocation leaves after `loanRepayments`. `billsAndPots` = joint bills − `fixedInvesting` + `loanOverpay`. With a cap, anything over cap × people goes to `addInvesting` and `cashEach` is at most the cap; without one, `cashEach` splits what is left evenly.
- `hub` is the household owner's ledger: their account receives pay and sends every transfer. `transfers[].kind`: `payIn` (that ledger's pay into the hub's account), `pot` and `investing` (hub's account → `group`), `cash` (hub's account → that ledger's cash account). £0 transfers are left out. `stays` is what the hub keeps afterwards, short when negative. `key` is opaque; send it back to tick.
- `groups` is where the money goes, largest first: each group, plus "Savings pots", "Investing" (fixed + add.) and "Cash accounts".
- `split` is the 50/30/20 check. Discretionary's `actual` absorbs any essential overspend, and saving's `actual` gains discretionary's spare. `status` is `over` (using > actual), `left` (using ≥ 95% of actual) or `spare`.
- `biggest` is the top 8 joint bills this month, savings pots and investments left out.
- `bills` lists joint bills and the viewer's own personal bills only; other members' personal bills show only in their `cashAccounts` totals.
- `forecast` is 12 months from `month`: `bills` (bill and loan kinds plus the overpay), `potsAndSavings` (pot and saving kinds), and `extraBills` names the month-specific bills landing that month. `isShort` is true when the cash falls under the cap.
