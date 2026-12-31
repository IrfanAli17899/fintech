-- Payments schema baseline. Payments runs money that crosses a rail: it
-- records what was asked (an intent), places a managed hold in the ledger,
-- and tells the rail through an outbox. It never touches ledger tables; the
-- ledger is reached through its api only.

CREATE SCHEMA IF NOT EXISTS payments;

CREATE TYPE payments.intent_result AS ENUM ('settled', 'failed', 'cancelled');
CREATE TYPE payments.rail_command AS ENUM ('initiate', 'cancel', 'refund');

-- what a caller asked for. Written before anything else happens, so a crash
-- at any later step leaves a record that repair can finish from.
CREATE TABLE payments.intents (
  id              UUID PRIMARY KEY DEFAULT uuidv7(),
  idempotency_key TEXT NOT NULL UNIQUE CHECK (idempotency_key <> ''),
  request_hash    TEXT NOT NULL,
  rail            TEXT NOT NULL CHECK (rail <> ''), -- rails are plugins, so not an enum
  kind            TEXT NOT NULL CHECK (kind <> ''),
  amount          BIGINT NOT NULL CHECK (amount > 0),
  currency        CHAR(3) NOT NULL,
  debit_account   UUID NOT NULL,                    -- ledger account ids: correlation only, no FK
  credit_account  UUID NOT NULL,
  parent_intent_id UUID REFERENCES payments.intents(id), -- a refund: the payment it sends back
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT intents_two_accounts CHECK (debit_account <> credit_account),
  CONSTRAINT intents_refund_has_parent CHECK ((kind = 'refund') = (parent_intent_id IS NOT NULL))
);
CREATE INDEX intents_parent_idx ON payments.intents(parent_intent_id) WHERE parent_intent_id IS NOT NULL;

-- the managed pending ledger transaction placed for an intent: a hold, or for
-- a refund a pending reversal. Written in the same transaction as the rail
-- command, so a hold row always means the rail will be told.
CREATE TABLE payments.intent_holds (
  intent_id             UUID PRIMARY KEY REFERENCES payments.intents(id),
  ledger_transaction_id UUID NOT NULL UNIQUE,
  created_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- how an intent ended. One per intent.
CREATE TABLE payments.intent_results (
  intent_id  UUID PRIMARY KEY REFERENCES payments.intents(id),
  result     payments.intent_result NOT NULL,
  reason     TEXT,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- status is derived, never stored: requested (nothing placed yet),
-- processing (held, waiting for the rail), then the result
CREATE VIEW payments.intents_current AS
SELECT i.id, i.idempotency_key, i.request_hash, i.rail, i.kind, i.amount, i.currency,
  i.debit_account, i.credit_account, i.parent_intent_id, i.created_at, h.ledger_transaction_id,
  COALESCE(r.result::text, CASE WHEN h.intent_id IS NULL THEN 'requested' ELSE 'processing' END) AS status,
  r.reason
FROM payments.intents i
LEFT JOIN payments.intent_holds h ON h.intent_id = i.id
LEFT JOIN payments.intent_results r ON r.intent_id = i.id;

-- commands for the rail, written in the same transaction as the fact that
-- needs them; a relay sends each one with lease and backoff. Work state.
CREATE TABLE payments.rail_commands (
  id                 UUID PRIMARY KEY DEFAULT uuidv7(),
  command            payments.rail_command NOT NULL,
  rail               TEXT NOT NULL,
  intent_id          UUID NOT NULL REFERENCES payments.intents(id),
  original_intent_id UUID REFERENCES payments.intents(id), -- refund only: the payment refunded
  amount             BIGINT NOT NULL CHECK (amount > 0),
  currency           CHAR(3),                              -- initiate only
  kind               TEXT,                                 -- initiate only
  created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  sent_at            TIMESTAMPTZ,
  claimed_until      TIMESTAMPTZ,
  attempt_count      INT NOT NULL DEFAULT 0,
  next_attempt_at    TIMESTAMPTZ,
  last_error         TEXT,
  UNIQUE (command, intent_id),
  CONSTRAINT rail_commands_original_for_refunds CHECK ((command = 'refund') = (original_intent_id IS NOT NULL)),
  CONSTRAINT rail_commands_initiate_complete CHECK ((command = 'initiate') = (currency IS NOT NULL AND kind IS NOT NULL))
);
CREATE INDEX rail_commands_due_idx ON payments.rail_commands(next_attempt_at NULLS FIRST, created_at) WHERE sent_at IS NULL;

CREATE FUNCTION payments.reject_mutation() RETURNS trigger AS $$
BEGIN
  RAISE EXCEPTION 'payment records are append-only: % on % not allowed', TG_OP, TG_TABLE_NAME
    USING ERRCODE = 'restrict_violation';
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER intents_immutable BEFORE UPDATE OR DELETE ON payments.intents
  FOR EACH ROW EXECUTE FUNCTION payments.reject_mutation();
CREATE TRIGGER intent_holds_immutable BEFORE UPDATE OR DELETE ON payments.intent_holds
  FOR EACH ROW EXECUTE FUNCTION payments.reject_mutation();
CREATE TRIGGER intent_results_immutable BEFORE UPDATE OR DELETE ON payments.intent_results
  FOR EACH ROW EXECUTE FUNCTION payments.reject_mutation();
CREATE TRIGGER intents_no_truncate BEFORE TRUNCATE ON payments.intents
  FOR EACH STATEMENT EXECUTE FUNCTION payments.reject_mutation();
CREATE TRIGGER intent_holds_no_truncate BEFORE TRUNCATE ON payments.intent_holds
  FOR EACH STATEMENT EXECUTE FUNCTION payments.reject_mutation();
CREATE TRIGGER intent_results_no_truncate BEFORE TRUNCATE ON payments.intent_results
  FOR EACH STATEMENT EXECUTE FUNCTION payments.reject_mutation();

-- UPDATE stays granted on intents: locking a row (SELECT ... FOR UPDATE)
-- needs it, and the trigger refuses every update anyway
DO $$
BEGIN
  EXECUTE format('REVOKE DELETE, TRUNCATE ON payments.intents FROM %I', current_user);
  EXECUTE format('REVOKE UPDATE, DELETE, TRUNCATE ON payments.intent_holds FROM %I', current_user);
  EXECUTE format('REVOKE UPDATE, DELETE, TRUNCATE ON payments.intent_results FROM %I', current_user);
END $$;
