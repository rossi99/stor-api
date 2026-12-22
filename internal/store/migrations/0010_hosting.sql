-- Rate limits live here because the hosted API runs as several short-lived processes.
-- full_at is when the key's allowance is full again; a row in the past carries no state.
CREATE TABLE rate_limits (
    key     text PRIMARY KEY,
    full_at timestamptz NOT NULL
);

-- One row per finished backup, so a missed night can be noticed.
CREATE TABLE backup_runs (
    finished_at timestamptz PRIMARY KEY DEFAULT now(),
    bytes       bigint NOT NULL
);
