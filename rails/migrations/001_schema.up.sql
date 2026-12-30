-- Rails schema baseline (v0.1.0). The history that led here is in
-- docs/stories; from this baseline on, migrations are append-only.
--
-- What the rail was asked and what it said are facts and never change
-- (attempts, decisions). Only the delivery of a decision to payments is
-- mutable work state (deliveries).

CREATE SCHEMA IF NOT EXISTS rails;

CREATE TYPE rails.decision_kind AS ENUM ('settle', 'cancel', 'refund');
CREATE TYPE rails.decision AS ENUM ('settled', 'bounced', 'cancelled');

-- one movement of money through an external rail, as payments asked for it
CREATE TABLE rails.attempts (
  ref            TEXT PRIMARY KEY,               -- the rail's own reference
  rail           TEXT NOT NULL,                  -- rails are plugins, so not an enum
  intent_id UUID NOT NULL UNIQUE,           -- correlation only; no FK into payments
  amount         BIGINT NOT NULL CHECK (amount > 0),
  currency       CHAR(3) NOT NULL,
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- what the rail decided about an attempt: its fate (settle or cancel, at most
-- one) or a refund (one per key). The attempt's state is derived from these.
CREATE TABLE rails.decisions (
  ref        TEXT NOT NULL REFERENCES rails.attempts(ref),
  kind       rails.decision_kind NOT NULL,
  key        TEXT NOT NULL DEFAULT '',          -- the refund's key; '' for settle and cancel
  amount     BIGINT NOT NULL CHECK (amount > 0),
  decision   rails.decision NOT NULL,
  reason     TEXT,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (ref, kind, key),
  CONSTRAINT decisions_key_matches_kind CHECK ((kind = 'refund') = (key <> '')),
  -- a cancel is always "cancelled"; settles and refunds settle or bounce
  CONSTRAINT decisions_decision_matches_kind CHECK ((kind = 'cancel') = (decision = 'cancelled'))
);
-- an attempt settles, bounces or is cancelled once: never two fates
CREATE UNIQUE INDEX decisions_one_fate_idx ON rails.decisions(ref) WHERE kind IN ('settle', 'cancel');

-- handing a decision to payments: leased by the outcome worker, backed off
-- on failure, acked with applied_at. A decision with no delivery row needs no
-- payments action.
CREATE TABLE rails.deliveries (
  ref             TEXT NOT NULL,
  kind            rails.decision_kind NOT NULL,
  key             TEXT NOT NULL,
  applied_at      TIMESTAMPTZ,
  claimed_until   TIMESTAMPTZ,
  attempt_count   INT NOT NULL DEFAULT 0,
  next_attempt_at TIMESTAMPTZ,
  last_error      TEXT,
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (ref, kind, key),
  FOREIGN KEY (ref, kind, key) REFERENCES rails.decisions(ref, kind, key)
);
-- what ClaimDue scans: undelivered work, by retry time
CREATE INDEX deliveries_due_idx ON rails.deliveries(next_attempt_at NULLS FIRST, created_at)
  WHERE applied_at IS NULL;

CREATE FUNCTION rails.reject_mutation() RETURNS trigger AS $$
BEGIN
  RAISE EXCEPTION 'rail facts are append-only: % on % not allowed', TG_OP, TG_TABLE_NAME
    USING ERRCODE = 'restrict_violation';
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER attempts_immutable BEFORE UPDATE OR DELETE ON rails.attempts
  FOR EACH ROW EXECUTE FUNCTION rails.reject_mutation();
CREATE TRIGGER decisions_immutable BEFORE UPDATE OR DELETE ON rails.decisions
  FOR EACH ROW EXECUTE FUNCTION rails.reject_mutation();
CREATE TRIGGER attempts_no_truncate BEFORE TRUNCATE ON rails.attempts
  FOR EACH STATEMENT EXECUTE FUNCTION rails.reject_mutation();
CREATE TRIGGER decisions_no_truncate BEFORE TRUNCATE ON rails.decisions
  FOR EACH STATEMENT EXECUTE FUNCTION rails.reject_mutation();

-- UPDATE stays granted on attempts: locking a row (SELECT ... FOR UPDATE)
-- needs it, and the trigger refuses every update anyway
DO $$
BEGIN
  EXECUTE format('REVOKE DELETE, TRUNCATE ON rails.attempts FROM %I', current_user);
  EXECUTE format('REVOKE UPDATE, DELETE, TRUNCATE ON rails.decisions FROM %I', current_user);
END $$;

-- The bank's statement: what actually moved through each rail's settlement
-- account, as imported. Insert-only, like any record received from outside.
-- Reconciliation matches every line with a settled decision (three-way:
-- payments and the ledger against the rail's decisions, the decisions
-- against the bank).
CREATE TABLE rails.statement_lines (
  id          UUID PRIMARY KEY DEFAULT uuidv7(),
  rail        TEXT NOT NULL,
  ref         TEXT NOT NULL,              -- the end-to-end reference the rail gave the bank
  kind        rails.decision_kind NOT NULL CHECK (kind <> 'cancel'), -- a cancel moves no money
  key         TEXT NOT NULL DEFAULT '',   -- refunds: which refund
  amount      BIGINT NOT NULL CHECK (amount > 0),
  currency    CHAR(3) NOT NULL,
  imported_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX statement_lines_match_idx ON rails.statement_lines(ref, kind, key);
CREATE INDEX statement_lines_rail_idx ON rails.statement_lines(rail, imported_at DESC);

CREATE TRIGGER statement_lines_immutable BEFORE UPDATE OR DELETE ON rails.statement_lines
  FOR EACH ROW EXECUTE FUNCTION rails.reject_mutation();
CREATE TRIGGER statement_lines_no_truncate BEFORE TRUNCATE ON rails.statement_lines
  FOR EACH STATEMENT EXECUTE FUNCTION rails.reject_mutation();
DO $$
BEGIN
  EXECUTE format('REVOKE UPDATE, DELETE, TRUNCATE ON rails.statement_lines FROM %I', current_user);
END $$;
