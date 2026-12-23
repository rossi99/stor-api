-- The code emailed to an address before it can have a password account. There is no user yet, so the email is the key.
CREATE TABLE sign_up_codes (
    email      text PRIMARY KEY CHECK (email = lower(email)),
    code_hash  bytea NOT NULL,
    expires_at timestamptz NOT NULL,
    attempts   int NOT NULL DEFAULT 0,
    sent_at    timestamptz NOT NULL DEFAULT now()
);
