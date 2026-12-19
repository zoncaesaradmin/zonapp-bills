CREATE TABLE IF NOT EXISTS monthly_fee_exclusions (
    account_id text NOT NULL,
    provider_id text NOT NULL,
    zonity_id text NOT NULL,
    user_id text NOT NULL,
    PRIMARY KEY (account_id, provider_id, zonity_id, user_id)
);

CREATE TABLE IF NOT EXISTS monthly_fee_schedules (
    id INTEGER PRIMARY KEY,
    account_id TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    zonity_id TEXT NOT NULL,
    zonity_name TEXT NOT NULL,
    provider_name TEXT NOT NULL,
    request_id TEXT NOT NULL,
    description TEXT NOT NULL CHECK (length(description) BETWEEN 1 AND 200),
    amount_minor INTEGER NOT NULL CHECK (amount_minor BETWEEN 1 AND 1000000000),
    frequency TEXT NOT NULL CHECK (frequency IN ('once', 'weekly', 'fortnightly', 'monthly', 'quarterly', 'yearly')),
    start_on TEXT NOT NULL,
    end_on TEXT CHECK (end_on >= start_on),
    due_day INTEGER NOT NULL CHECK (due_day BETWEEN 0 AND 31),
    next_on TEXT NOT NULL CHECK (next_on >= start_on),
    version INTEGER NOT NULL DEFAULT 1,
    updated_by TEXT NOT NULL,
    deleted_at TIMESTAMP,
    UNIQUE (account_id, provider_id, zonity_id, request_id)
);
CREATE INDEX IF NOT EXISTS monthly_fee_schedules_due_idx ON monthly_fee_schedules(next_on, id) WHERE deleted_at IS NULL;

CREATE TABLE IF NOT EXISTS monthly_fee_schedule_recipients (
    schedule_id INTEGER NOT NULL REFERENCES monthly_fee_schedules(id),
    user_id TEXT NOT NULL,
    phone_suffix TEXT NOT NULL,
    PRIMARY KEY (schedule_id, user_id)
);

CREATE TABLE IF NOT EXISTS monthly_fee_batches (
    id INTEGER PRIMARY KEY,
    account_id text NOT NULL,
    provider_id text NOT NULL,
    zonity_id text NOT NULL,
    zonity_name text NOT NULL,
    provider_name text NOT NULL,
    month TEXT NOT NULL CHECK (substr(month,9,2)='01'),
    due_date TEXT NOT NULL,
    amount_minor bigint NOT NULL CHECK (amount_minor BETWEEN 1 AND 1000000000),
    description text NOT NULL CHECK (length(description) BETWEEN 1 AND 200),
    issued_by text NOT NULL,
    issued_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    schedule_id INTEGER REFERENCES monthly_fee_schedules(id),
    occurrence_on TEXT,
    frequency TEXT,
    UNIQUE (schedule_id, occurrence_on),
    UNIQUE (account_id, id),
    CHECK ((schedule_id IS NULL AND occurrence_on IS NULL) OR (schedule_id IS NOT NULL AND occurrence_on IS NOT NULL)),
    CHECK (due_date >= month)
);
CREATE UNIQUE INDEX IF NOT EXISTS monthly_fee_manual_batch_idx ON monthly_fee_batches(account_id, zonity_id, month)
    WHERE schedule_id IS NULL;
CREATE INDEX IF NOT EXISTS monthly_fee_batch_history_idx ON monthly_fee_batches(account_id, provider_id, zonity_id, month);

CREATE TABLE IF NOT EXISTS monthly_fee_bills (
    id INTEGER PRIMARY KEY,
    batch_id bigint NOT NULL,
    account_id text NOT NULL,
    user_id text NOT NULL,
    phone_suffix text NOT NULL,
    paid_at TIMESTAMP,
    recorded_by text,
    payment_reference text CHECK (length(payment_reference) BETWEEN 1 AND 100),
    UNIQUE (batch_id, user_id),
    FOREIGN KEY (account_id, batch_id) REFERENCES monthly_fee_batches(account_id, id),
    CHECK ((paid_at IS NULL AND recorded_by IS NULL AND payment_reference IS NULL)
        OR (paid_at IS NOT NULL AND recorded_by IS NOT NULL AND payment_reference IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS monthly_fee_bills_customer_idx ON monthly_fee_bills(account_id, user_id, id DESC);
