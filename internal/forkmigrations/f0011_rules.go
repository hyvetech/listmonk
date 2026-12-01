package forkmigrations

import "github.com/jmoiron/sqlx"

// f0011Rules adds rules (Funnels): a rule fires on a subscriber event of
// its brand (a type, optionally narrowed to one list, tag, sequence, step,
// campaign or URL), checks its conditions, and runs its actions. Each rule
// runs at most once per event (rule_runs), at most max_runs_per_subscriber
// times per subscriber (0: no limit), and every subscriber's rule actions
// per brand are capped per hour (automation.max_rule_actions_per_hour).
//
// The trigger's list, tag and sequence are foreign keys, so the database
// refuses to delete them while a rule uses them (checked at the end of the
// statement, so deleting a brand still cascades). A rule on one campaign's
// or step's e-mail (a link action) goes with it: it could never fire
// again. list_ids is every list of the brand the rule depends on (its
// trigger, conditions and actions, and the lists of the sequences and
// campaigns they name), for list permissions and the list move check.
//
// rule_runs.brand_id is the rule's (which never changes), for the hourly
// cap; runs go with their rule.
//
// It also gives the Super Admin role the automations permissions (added in
// f0009's phase without it), so its users see Automations in the admin.
func f0011Rules(tx *sqlx.Tx) error {
	_, err := tx.Exec(`
DO $$ BEGIN
    CREATE TYPE rule_origin AS ENUM ('manual', 'link');
EXCEPTION WHEN duplicate_object THEN NULL; END $$;

DO $$ BEGIN
    CREATE TYPE rule_run_status AS ENUM ('done', 'failed', 'capped');
EXCEPTION WHEN duplicate_object THEN NULL; END $$;

CREATE TABLE IF NOT EXISTS rules (
    id                      SERIAL PRIMARY KEY,
    brand_id                INTEGER NOT NULL REFERENCES brands(id) ON DELETE CASCADE ON UPDATE CASCADE,
    name                    TEXT NOT NULL,
    enabled                 BOOLEAN NOT NULL DEFAULT false,
    enabled_at              TIMESTAMP WITH TIME ZONE NULL,
    origin                  rule_origin NOT NULL DEFAULT 'manual',

    trigger_type            subscriber_event_type NOT NULL,
    trigger_list_id         INTEGER NULL REFERENCES lists(id) ON UPDATE CASCADE,
    trigger_tag_id          INTEGER NULL REFERENCES tags(id) ON UPDATE CASCADE,
    trigger_sequence_id     INTEGER NULL REFERENCES sequences(id) ON UPDATE CASCADE,
    trigger_step_id         INTEGER NULL REFERENCES sequence_steps(id) ON DELETE CASCADE ON UPDATE CASCADE,
    trigger_campaign_id     INTEGER NULL REFERENCES campaigns(id) ON DELETE CASCADE ON UPDATE CASCADE,
    trigger_url             TEXT NULL,

    conditions              JSONB NULL,
    actions                 JSONB NOT NULL DEFAULT '[]',
    max_runs_per_subscriber INTEGER NOT NULL DEFAULT 1 CHECK (max_runs_per_subscriber >= 0),
    list_ids                INTEGER[] NOT NULL DEFAULT '{}',

    created_at              TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    updated_at              TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_rules_brand ON rules(brand_id);
CREATE INDEX IF NOT EXISTS idx_rules_enabled ON rules(trigger_type) WHERE enabled;
CREATE INDEX IF NOT EXISTS idx_rules_trigger_list ON rules(trigger_list_id) WHERE trigger_list_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_rules_trigger_tag ON rules(trigger_tag_id) WHERE trigger_tag_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_rules_trigger_seq ON rules(trigger_sequence_id) WHERE trigger_sequence_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS rule_runs (
    id            BIGSERIAL PRIMARY KEY,
    rule_id       INTEGER NOT NULL REFERENCES rules(id) ON DELETE CASCADE ON UPDATE CASCADE,
    event_id      BIGINT NOT NULL REFERENCES subscriber_events(id) ON DELETE CASCADE ON UPDATE CASCADE,
    brand_id      INTEGER NOT NULL,
    subscriber_id INTEGER NOT NULL REFERENCES subscribers(id) ON DELETE CASCADE ON UPDATE CASCADE,
    status        rule_run_status NOT NULL,
    actions       INTEGER NOT NULL DEFAULT 0,
    error         TEXT NULL,
    created_at    TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    UNIQUE (rule_id, event_id)
);
-- Runs per rule and subscriber (max_runs_per_subscriber), a rule's runs
-- newest first, its run count and last run, the hourly cap per subscriber
-- and brand, and cascades.
CREATE INDEX IF NOT EXISTS idx_rule_runs_rule_sub ON rule_runs(rule_id, subscriber_id) INCLUDE (status);
CREATE INDEX IF NOT EXISTS idx_rule_runs_rule_id ON rule_runs(rule_id, id);
CREATE INDEX IF NOT EXISTS idx_rule_runs_stats ON rule_runs(rule_id, created_at) WHERE status != 'capped';
CREATE INDEX IF NOT EXISTS idx_rule_runs_sub ON rule_runs(subscriber_id, brand_id, created_at);
CREATE INDEX IF NOT EXISTS idx_rule_runs_event ON rule_runs(event_id);

INSERT INTO settings (key, value) VALUES ('automation.max_rule_actions_per_hour', '20')
    ON CONFLICT (key) DO NOTHING;

-- The Super Admin role gets the automations permissions, as upstream's
-- migrations give it new ones: the admin's menus and buttons read the
-- role's permissions.
UPDATE roles SET permissions = permissions || '{automations:get}' WHERE id = 1 AND NOT permissions @> '{automations:get}';
UPDATE roles SET permissions = permissions || '{automations:manage}' WHERE id = 1 AND NOT permissions @> '{automations:manage}';
`)
	return err
}
