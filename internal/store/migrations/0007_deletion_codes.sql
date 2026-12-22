-- One active emailed code per account; only a hash is kept, and a wrong guess counts against it.
CREATE TABLE deletion_codes (
    user_id    uuid PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    code_hash  bytea NOT NULL,
    expires_at timestamptz NOT NULL,
    attempts   int NOT NULL DEFAULT 0,
    sent_at    timestamptz NOT NULL DEFAULT now()
);
