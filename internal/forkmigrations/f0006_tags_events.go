package forkmigrations

import "github.com/jmoiron/sqlx"

// f0006TagsEvents adds brand-scoped subscriber tags and the subscriber
// event log. Only tag events are written until the event collector
// (Phase 7) adds the rest; the type enum has every type up front so later
// phases don't alter it.
//
// subscriber_events.xid is the writing transaction's ID, so a reader can
// tail the table by (xid, id) without missing rows from transactions that
// commit out of ID order.
func f0006TagsEvents(tx *sqlx.Tx) error {
	_, err := tx.Exec(`
DO $$ BEGIN
    CREATE TYPE tag_source AS ENUM ('manual', 'import', 'api', 'form', 'rule', 'link', 'sequence');
EXCEPTION WHEN duplicate_object THEN NULL; END $$;

DO $$ BEGIN
    CREATE TYPE subscriber_event_type AS ENUM (
        'subscribed', 'confirmed', 'unsubscribed', 'tag_added', 'tag_removed',
        'link_clicked', 'email_opened', 'step_sent', 'sequence_entered',
        'sequence_completed', 'sequence_converted', 'sequence_exited');
EXCEPTION WHEN duplicate_object THEN NULL; END $$;

CREATE TABLE IF NOT EXISTS tags (
    id                SERIAL PRIMARY KEY,
    brand_id          INTEGER NOT NULL REFERENCES brands(id) ON DELETE CASCADE ON UPDATE CASCADE,
    name              TEXT NOT NULL,
    slug              TEXT NOT NULL,
    color             TEXT NOT NULL DEFAULT '',
    description       TEXT NOT NULL DEFAULT '',
    public_assignable BOOLEAN NOT NULL DEFAULT false,
    created_at        TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    UNIQUE (brand_id, slug)
);

CREATE TABLE IF NOT EXISTS subscriber_tags (
    subscriber_id INTEGER NOT NULL REFERENCES subscribers(id) ON DELETE CASCADE ON UPDATE CASCADE,
    tag_id        INTEGER NOT NULL REFERENCES tags(id) ON DELETE CASCADE ON UPDATE CASCADE,
    source        tag_source NOT NULL,
    source_ref    TEXT NULL,
    created_at    TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    PRIMARY KEY (subscriber_id, tag_id)
);
CREATE INDEX IF NOT EXISTS idx_subscriber_tags_tag_id ON subscriber_tags(tag_id);

CREATE TABLE IF NOT EXISTS subscriber_events (
    id            BIGSERIAL PRIMARY KEY,
    brand_id      INTEGER NOT NULL REFERENCES brands(id) ON DELETE CASCADE ON UPDATE CASCADE,
    subscriber_id INTEGER NOT NULL REFERENCES subscribers(id) ON DELETE CASCADE ON UPDATE CASCADE,
    type          subscriber_event_type NOT NULL,
    ref           JSONB NOT NULL DEFAULT '{}',
    source_key    TEXT NULL UNIQUE,
    xid           XID8 NOT NULL DEFAULT pg_current_xact_id(),
    created_at    TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_subscriber_events_brand_sub ON subscriber_events(brand_id, subscriber_id, created_at);
CREATE INDEX IF NOT EXISTS idx_subscriber_events_sub ON subscriber_events(subscriber_id);

-- Tags from a public form for double opt-in lists, held until the
-- subscriber confirms one of those lists, so nobody can tag someone else
-- by submitting their address.
CREATE TABLE IF NOT EXISTS pending_form_tags (
    subscriber_id INTEGER NOT NULL REFERENCES subscribers(id) ON DELETE CASCADE ON UPDATE CASCADE,
    tag_id        INTEGER NOT NULL REFERENCES tags(id) ON DELETE CASCADE ON UPDATE CASCADE,
    list_id       INTEGER NOT NULL REFERENCES lists(id) ON DELETE CASCADE ON UPDATE CASCADE,
    created_at    TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    PRIMARY KEY (subscriber_id, tag_id, list_id)
);
`)
	return err
}
