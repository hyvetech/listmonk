package forkmigrations

import "github.com/jmoiron/sqlx"

// f0009Sequences adds sequences (autoresponders): sequences, their steps
// (each backed by one campaign of type `sequence`), enrollments and sends.
//
// A sequence's list can't be deleted while the sequence exists, and a
// step's campaign can't be deleted while the step exists (steps with sends
// are archived, never deleted). Subscriber deletes cascade.
func f0009Sequences(tx *sqlx.Tx) error {
	_, err := tx.Exec(`
DO $$ BEGIN
    CREATE TYPE sequence_status AS ENUM ('draft', 'active', 'paused', 'archived');
EXCEPTION WHEN duplicate_object THEN NULL; END $$;
DO $$ BEGIN
    CREATE TYPE sequence_trigger AS ENUM ('on_subscribe', 'on_confirm', 'tag_added', 'manual');
EXCEPTION WHEN duplicate_object THEN NULL; END $$;
DO $$ BEGIN
    CREATE TYPE sequence_resubscribe AS ENUM ('ignore', 'restart');
EXCEPTION WHEN duplicate_object THEN NULL; END $$;
DO $$ BEGIN
    CREATE TYPE sequence_step_status AS ENUM ('active', 'paused', 'archived');
EXCEPTION WHEN duplicate_object THEN NULL; END $$;
DO $$ BEGIN
    CREATE TYPE sequence_delay_unit AS ENUM ('minutes', 'hours', 'days');
EXCEPTION WHEN duplicate_object THEN NULL; END $$;
DO $$ BEGIN
    CREATE TYPE enrollment_status AS ENUM ('active', 'paused', 'completed', 'converted', 'stopped');
EXCEPTION WHEN duplicate_object THEN NULL; END $$;
DO $$ BEGIN
    CREATE TYPE enrollment_stop_reason AS ENUM ('unsubscribed', 'blocklisted', 'list_removed', 'exit_condition',
        'moved', 'manual', 'sequence_archived');
EXCEPTION WHEN duplicate_object THEN NULL; END $$;
DO $$ BEGIN
    CREATE TYPE enrollment_via AS ENUM ('trigger', 'rule', 'manual', 'api');
EXCEPTION WHEN duplicate_object THEN NULL; END $$;
DO $$ BEGIN
    CREATE TYPE sequence_send_status AS ENUM ('queued', 'sent', 'failed', 'skipped');
EXCEPTION WHEN duplicate_object THEN NULL; END $$;

CREATE TABLE IF NOT EXISTS sequences (
    id                SERIAL PRIMARY KEY,
    uuid              UUID NOT NULL UNIQUE DEFAULT GEN_RANDOM_UUID(),
    brand_id          INTEGER NOT NULL REFERENCES brands(id) ON DELETE RESTRICT ON UPDATE CASCADE,
    list_id           INTEGER NOT NULL REFERENCES lists(id) ON DELETE RESTRICT ON UPDATE CASCADE,
    name              TEXT NOT NULL,
    description       TEXT NOT NULL DEFAULT '',
    status            sequence_status NOT NULL DEFAULT 'draft',
    trigger           sequence_trigger NOT NULL DEFAULT 'on_subscribe',
    trigger_tag_id    INTEGER NULL REFERENCES tags(id) ON DELETE RESTRICT ON UPDATE CASCADE,
    entry_conditions  JSONB NULL,
    exit_conditions   JSONB NULL,
    goal              JSONB NULL,
    stop_on_goal      BOOLEAN NOT NULL DEFAULT TRUE,
    allow_reentry     BOOLEAN NOT NULL DEFAULT FALSE,
    on_resubscribe    sequence_resubscribe NOT NULL DEFAULT 'ignore',
    send_window_start TIME NULL,
    send_window_end   TIME NULL,
    timezone          TEXT NOT NULL DEFAULT 'UTC',
    skip_weekends     BOOLEAN NOT NULL DEFAULT FALSE,
    activated_at      TIMESTAMP WITH TIME ZONE NULL,
    paused_at         TIMESTAMP WITH TIME ZONE NULL,
    created_at        TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    CHECK (trigger != 'tag_added' OR trigger_tag_id IS NOT NULL)
);
CREATE INDEX IF NOT EXISTS idx_sequences_brand ON sequences(brand_id);
CREATE INDEX IF NOT EXISTS idx_sequences_list ON sequences(list_id);
CREATE INDEX IF NOT EXISTS idx_sequences_trigger_tag ON sequences(trigger_tag_id);

-- position orders the steps; it's unique per sequence (deferred, so a
-- reorder can swap positions in one transaction).
CREATE TABLE IF NOT EXISTS sequence_steps (
    id              SERIAL PRIMARY KEY,
    uuid            UUID NOT NULL UNIQUE DEFAULT GEN_RANDOM_UUID(),
    sequence_id     INTEGER NOT NULL REFERENCES sequences(id) ON DELETE CASCADE ON UPDATE CASCADE,
    position        INTEGER NOT NULL,
    delay_value     INTEGER NOT NULL DEFAULT 0 CHECK (delay_value >= 0),
    delay_unit      sequence_delay_unit NOT NULL DEFAULT 'days',
    status          sequence_step_status NOT NULL DEFAULT 'active',
    send_conditions JSONB NULL,
    on_send_actions JSONB NULL,
    campaign_id     INTEGER NOT NULL UNIQUE REFERENCES campaigns(id) ON DELETE RESTRICT ON UPDATE CASCADE,
    created_at      TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    CONSTRAINT sequence_steps_position UNIQUE (sequence_id, position) DEFERRABLE INITIALLY DEFERRED
);

CREATE TABLE IF NOT EXISTS sequence_enrollments (
    id                 BIGSERIAL PRIMARY KEY,
    sequence_id        INTEGER NOT NULL REFERENCES sequences(id) ON DELETE CASCADE ON UPDATE CASCADE,
    subscriber_id      INTEGER NOT NULL REFERENCES subscribers(id) ON DELETE CASCADE ON UPDATE CASCADE,
    status             enrollment_status NOT NULL DEFAULT 'active',
    stopped_reason     enrollment_stop_reason NULL,
    enrolled_via       enrollment_via NOT NULL DEFAULT 'trigger',
    source_ref         TEXT NULL,
    last_position_sent INTEGER NOT NULL DEFAULT 0,
    next_send_at       TIMESTAMP WITH TIME ZONE NULL,
    enrolled_at        TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    completed_at       TIMESTAMP WITH TIME ZONE NULL,
    converted_at       TIMESTAMP WITH TIME ZONE NULL,
    updated_at         TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_enrollments_current ON sequence_enrollments(sequence_id, subscriber_id)
    WHERE status IN ('active', 'paused');
-- Every enrollment of a sequence (counts, re-entry checks), of a
-- subscriber (their history, cascades), and the sender's due ones.
CREATE INDEX IF NOT EXISTS idx_enrollments_seq ON sequence_enrollments(sequence_id, subscriber_id);
CREATE INDEX IF NOT EXISTS idx_enrollments_sub ON sequence_enrollments(subscriber_id, sequence_id);
CREATE INDEX IF NOT EXISTS idx_enrollments_due ON sequence_enrollments(next_send_at) WHERE status = 'active';

CREATE TABLE IF NOT EXISTS sequence_sends (
    id              BIGSERIAL PRIMARY KEY,
    enrollment_id   BIGINT NOT NULL REFERENCES sequence_enrollments(id) ON DELETE CASCADE ON UPDATE CASCADE,
    step_id         INTEGER NOT NULL REFERENCES sequence_steps(id) ON DELETE CASCADE ON UPDATE CASCADE,
    subscriber_id   INTEGER NOT NULL REFERENCES subscribers(id) ON DELETE CASCADE ON UPDATE CASCADE,
    campaign_id     INTEGER NOT NULL REFERENCES campaigns(id) ON DELETE CASCADE ON UPDATE CASCADE,
    status          sequence_send_status NOT NULL DEFAULT 'queued',
    skip_reason     TEXT NULL,
    attempts        INTEGER NOT NULL DEFAULT 0,
    error           TEXT NULL,
    error_code      TEXT NULL,
    next_attempt_at TIMESTAMP WITH TIME ZONE NULL,
    created_at      TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    sent_at         TIMESTAMP WITH TIME ZONE NULL,
    UNIQUE (enrollment_id, step_id)
);
CREATE INDEX IF NOT EXISTS idx_sends_step ON sequence_sends(step_id, status);
CREATE INDEX IF NOT EXISTS idx_sends_sub ON sequence_sends(subscriber_id);
CREATE INDEX IF NOT EXISTS idx_sends_campaign ON sequence_sends(campaign_id);
CREATE INDEX IF NOT EXISTS idx_sends_retry ON sequence_sends(next_attempt_at) WHERE status = 'failed' AND next_attempt_at IS NOT NULL;
`)
	return err
}
