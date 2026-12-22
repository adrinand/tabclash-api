-- Group-only matches and ratings, friendly matches, dispute resolution,
-- immutable agreed results, and persisted engagement/XP/achievement jobs.

-- General matches and general ratings are removed. Any legacy disputed row is
-- normalized to valid before the new terminal lifecycle constraints apply.
DELETE FROM matches WHERE group_id IS NULL;
UPDATE matches
SET state = 'valid', valid_at = COALESCE(valid_at, now())
WHERE state = 'disputed';
DELETE FROM match_events WHERE type IN ('general_excluded', 'general_reinstated');

-- Users: remove general-board/platform fields and add local timezone.
ALTER TABLE users
    DROP COLUMN leaderboard_opt_in,
    DROP COLUMN general_board_status,
    DROP COLUMN is_platform_admin,
    ADD COLUMN timezone text NOT NULL DEFAULT 'UTC'
        CONSTRAINT users_timezone_nonempty_check CHECK (char_length(timezone) > 0);

-- Matches: required group, friendly flag, explicit confirmation fields, group-only
-- state machine.
ALTER TABLE matches
    ALTER COLUMN group_id SET NOT NULL,
    DROP COLUMN general_excluded,
    ADD COLUMN friendly boolean NOT NULL DEFAULT false,
    ADD COLUMN confirmed_by uuid REFERENCES users (id),
    ADD COLUMN confirmed_at timestamptz,
    ADD COLUMN rating_applied_at timestamptz;
ALTER TABLE matches DROP CONSTRAINT matches_state_check;
ALTER TABLE matches ADD CONSTRAINT matches_state_check
    CHECK (state IN ('open', 'expired', 'pending', 'disputed', 'valid', 'voided'));
ALTER TABLE match_events DROP CONSTRAINT match_events_type_check;
ALTER TABLE match_events ADD CONSTRAINT match_events_type_check
    CHECK (type IN (
        'created', 'shared', 'joined', 'submitted', 'confirmed', 'disputed',
        'auto_validated', 'expired', 'voided', 'edited', 'resolved'
    ));

CREATE INDEX matches_rating_unapplied_idx
    ON matches (group_id, sport, format, valid_at, id)
    WHERE state = 'valid' AND NOT friendly AND rating_applied_at IS NULL;

-- General-match fraud flags are removed.
DROP TABLE fraud_flags;

-- Group-only rating tables.
DELETE FROM rating_snapshots WHERE scope_type = 'general';
DELETE FROM rating_changes WHERE scope_type = 'general';
DROP INDEX rating_snapshots_general_unique;
DROP INDEX rating_snapshots_general_leaderboard_idx;
DROP INDEX rating_snapshots_group_unique;
DROP INDEX rating_snapshots_group_leaderboard_idx;
ALTER TABLE rating_snapshots DROP CONSTRAINT rating_snapshots_scope_check;
ALTER TABLE rating_snapshots DROP CONSTRAINT rating_snapshots_scope_type_check;
ALTER TABLE rating_snapshots DROP COLUMN scope_type;
ALTER TABLE rating_snapshots ALTER COLUMN group_id SET NOT NULL;
ALTER TABLE rating_snapshots
    ADD COLUMN wins integer NOT NULL DEFAULT 0
        CONSTRAINT rating_snapshots_wins_check CHECK (wins >= 0),
    ADD COLUMN recent_form text NOT NULL DEFAULT ''
        CONSTRAINT rating_snapshots_recent_form_check CHECK (recent_form ~ '^[WL]{0,5}$');
CREATE UNIQUE INDEX rating_snapshots_group_unique
    ON rating_snapshots (user_id, group_id, sport, format);
CREATE INDEX rating_snapshots_group_leaderboard_idx
    ON rating_snapshots (group_id, sport, format, rating DESC, matches_played DESC);

DROP INDEX rating_changes_user_scope_idx;
ALTER TABLE rating_changes DROP CONSTRAINT rating_changes_scope_check;
ALTER TABLE rating_changes DROP CONSTRAINT rating_changes_scope_type_check;
ALTER TABLE rating_changes DROP CONSTRAINT rating_changes_weight_check;
ALTER TABLE rating_changes DROP CONSTRAINT rating_changes_weight_reason_check;
ALTER TABLE rating_changes
    DROP COLUMN scope_type,
    DROP COLUMN weight,
    DROP COLUMN weight_reason;
ALTER TABLE rating_changes ALTER COLUMN group_id SET NOT NULL;
CREATE INDEX rating_changes_user_scope_idx
    ON rating_changes (user_id, group_id, sport, format, created_at);

-- Disputes move a pending match into the unsettled disputed state until an
-- owner/admin agrees the score (valid) or voids it.
CREATE TABLE match_disputes (
    id uuid PRIMARY KEY,
    match_id uuid NOT NULL REFERENCES matches (id) ON DELETE CASCADE,
    opened_by uuid NOT NULL REFERENCES users (id),
    reason text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'open'
        CONSTRAINT match_disputes_status_check
        CHECK (status IN ('open', 'resolved')),
    resolution text
        CONSTRAINT match_disputes_resolution_check
        CHECK (resolution IS NULL OR resolution IN ('valid', 'voided')),
    resolved_by uuid REFERENCES users (id),
    resolved_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT match_disputes_reason_length_check CHECK (char_length(reason) <= 500),
    CONSTRAINT match_disputes_resolution_state_check CHECK (
        (status = 'open' AND resolution IS NULL AND resolved_by IS NULL AND resolved_at IS NULL)
        OR (status = 'resolved' AND resolution IS NOT NULL AND resolved_by IS NOT NULL AND resolved_at IS NOT NULL)
    )
);
CREATE UNIQUE INDEX match_disputes_one_open_per_match
    ON match_disputes (match_id)
    WHERE status = 'open';
CREATE INDEX match_disputes_match_id_created_at_idx
    ON match_disputes (match_id, created_at DESC);
CREATE INDEX match_disputes_status_created_at_idx
    ON match_disputes (status, created_at);

-- Persisted Postgres job queue (ADRs 0033/0034).
CREATE TABLE jobs (
    id uuid PRIMARY KEY,
    kind text NOT NULL
        CONSTRAINT jobs_kind_check
        CHECK (kind IN (
            'match_reminder', 'match_expiry', 'result_auto_validate',
            'rating_apply', 'engagement_match_valid',
            'engagement_confirmation', 'achievement_backfill'
        )),
    dedupe_key text,
    payload jsonb NOT NULL DEFAULT '{}'::jsonb
        CONSTRAINT jobs_payload_object_check
        CHECK (jsonb_typeof(payload) = 'object'),
    status text NOT NULL DEFAULT 'queued'
        CONSTRAINT jobs_status_check
        CHECK (status IN ('queued', 'running', 'succeeded', 'failed')),
    attempts integer NOT NULL DEFAULT 0
        CONSTRAINT jobs_attempts_check CHECK (attempts >= 0),
    max_attempts integer NOT NULL DEFAULT 10
        CONSTRAINT jobs_max_attempts_check CHECK (max_attempts > 0),
    run_at timestamptz NOT NULL DEFAULT now(),
    locked_at timestamptz,
    locked_by text,
    last_error text,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    completed_at timestamptz,
    CONSTRAINT jobs_dedupe_key_nonempty_check
        CHECK (dedupe_key IS NULL OR char_length(dedupe_key) > 0)
);
CREATE UNIQUE INDEX jobs_active_dedupe_key_unique
    ON jobs (dedupe_key)
    WHERE dedupe_key IS NOT NULL AND status IN ('queued', 'running');
CREATE INDEX jobs_claim_idx ON jobs (status, run_at, id) WHERE status = 'queued';
CREATE INDEX jobs_running_idx ON jobs (status, locked_at) WHERE status = 'running';

-- Seeded achievement catalog and permanent unlocks.
CREATE TABLE achievements (
    code text PRIMARY KEY
        CONSTRAINT achievements_code_nonempty_check CHECK (char_length(code) > 0),
    name text NOT NULL,
    description text NOT NULL,
    icon text NOT NULL,
    criteria_type text NOT NULL
        CONSTRAINT achievements_criteria_type_check
        CHECK (criteria_type IN (
            'valid_matches', 'wins', 'win_streak', 'explicit_confirmations'
        )),
    threshold integer NOT NULL
        CONSTRAINT achievements_threshold_check CHECK (threshold > 0),
    sort_order integer NOT NULL,
    active boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now()
);

INSERT INTO achievements (code, name, description, icon, criteria_type, threshold, sort_order)
VALUES
    ('first_match', 'First match', 'Play your first valid match.', 'flag', 'valid_matches', 1, 10),
    ('first_win', 'First win', 'Win your first valid match.', 'trophy', 'wins', 1, 20),
    ('on_fire', 'On fire', 'Win five matches in a row.', 'fire', 'win_streak', 5, 30),
    ('regular', 'Regular', 'Play ten valid matches.', 'calendar', 'valid_matches', 10, 40),
    ('trusted_verifier', 'Trusted verifier', 'Confirm ten pending results as an opponent.', 'check', 'explicit_confirmations', 10, 50)
ON CONFLICT (code) DO NOTHING;

CREATE TABLE user_achievements (
    user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    achievement_code text NOT NULL REFERENCES achievements (code) ON DELETE CASCADE,
    unlocked_at timestamptz NOT NULL,
    PRIMARY KEY (user_id, achievement_code)
);
CREATE INDEX user_achievements_achievement_code_idx ON user_achievements (achievement_code);

CREATE TABLE xp_ledger (
    user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    amount integer NOT NULL
        CONSTRAINT xp_ledger_amount_check CHECK (amount > 0),
    source_type text NOT NULL
        CONSTRAINT xp_ledger_source_type_check
        CHECK (source_type IN (
            'valid_match', 'match_win', 'explicit_confirmation', 'achievement_unlocked'
        )),
    source_key text NOT NULL
        CONSTRAINT xp_ledger_source_key_nonempty_check CHECK (char_length(source_key) > 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, source_type, source_key)
);
CREATE INDEX xp_ledger_user_id_created_at_idx ON xp_ledger (user_id, created_at DESC);

-- In-app notifications carry structured payloads (for example the achievement
-- code unlocked by an engagement job).
ALTER TABLE notifications
    ADD COLUMN data jsonb NOT NULL DEFAULT '{}'::jsonb
        CONSTRAINT notifications_data_object_check
        CHECK (jsonb_typeof(data) = 'object');

-- Admin match resolutions/edits are audited alongside account deletion.
ALTER TABLE audit_events DROP CONSTRAINT audit_events_type_check;
ALTER TABLE audit_events ADD CONSTRAINT audit_events_type_check
    CHECK (type IN ('account_deleted', 'match_voided', 'match_resolved', 'match_edited'));

-- Evaluate existing history for the initial catalog once after deployment.
INSERT INTO jobs (id, kind, payload, dedupe_key, run_at)
VALUES ('01900000-0000-7000-8000-000000000777', 'achievement_backfill', '{}'::jsonb, 'achievement_backfill:initial', now())
ON CONFLICT DO NOTHING;

---- create above / drop below ----

DROP TABLE IF EXISTS xp_ledger;
DROP TABLE IF EXISTS user_achievements;
DROP TABLE IF EXISTS achievements;
DROP TABLE IF EXISTS jobs;
DROP TABLE IF EXISTS match_disputes;

ALTER TABLE notifications DROP COLUMN data;

DELETE FROM audit_events WHERE type IN ('match_voided', 'match_resolved', 'match_edited');
ALTER TABLE audit_events DROP CONSTRAINT audit_events_type_check;
ALTER TABLE audit_events ADD CONSTRAINT audit_events_type_check
    CHECK (type IN ('account_deleted'));

DROP INDEX rating_changes_user_scope_idx;
DROP INDEX rating_snapshots_group_unique;
DROP INDEX rating_snapshots_group_leaderboard_idx;
ALTER TABLE rating_changes
    ADD COLUMN scope_type text NOT NULL DEFAULT 'group',
    ADD COLUMN weight numeric NOT NULL DEFAULT 1.0,
    ADD COLUMN weight_reason text;
ALTER TABLE rating_changes ALTER COLUMN scope_type DROP DEFAULT;
ALTER TABLE rating_changes ALTER COLUMN group_id DROP NOT NULL;
ALTER TABLE rating_changes ADD CONSTRAINT rating_changes_scope_type_check
    CHECK (scope_type IN ('general', 'group'));
ALTER TABLE rating_changes ADD CONSTRAINT rating_changes_weight_check CHECK (weight > 0);
ALTER TABLE rating_changes ADD CONSTRAINT rating_changes_scope_check CHECK (
    (scope_type = 'general' AND group_id IS NULL)
    OR (scope_type = 'group' AND group_id IS NOT NULL)
);
ALTER TABLE rating_changes ADD CONSTRAINT rating_changes_weight_reason_check CHECK (
    (scope_type = 'general' AND weight_reason IS NOT NULL AND char_length(btrim(weight_reason)) > 0)
    OR (scope_type = 'group' AND weight_reason IS NULL)
);
CREATE INDEX rating_changes_user_scope_idx
    ON rating_changes (user_id, scope_type, group_id, sport, format, created_at);

ALTER TABLE rating_snapshots
    DROP COLUMN recent_form,
    DROP COLUMN wins,
    ADD COLUMN scope_type text NOT NULL DEFAULT 'group';
ALTER TABLE rating_snapshots ALTER COLUMN scope_type DROP DEFAULT;
ALTER TABLE rating_snapshots ALTER COLUMN group_id DROP NOT NULL;
ALTER TABLE rating_snapshots ADD CONSTRAINT rating_snapshots_scope_type_check
    CHECK (scope_type IN ('general', 'group'));
ALTER TABLE rating_snapshots ADD CONSTRAINT rating_snapshots_scope_check CHECK (
    (scope_type = 'general' AND group_id IS NULL)
    OR (scope_type = 'group' AND group_id IS NOT NULL)
);
CREATE UNIQUE INDEX rating_snapshots_general_unique
    ON rating_snapshots (user_id, sport, format)
    WHERE scope_type = 'general';
CREATE UNIQUE INDEX rating_snapshots_group_unique
    ON rating_snapshots (user_id, group_id, sport, format)
    WHERE scope_type = 'group';
CREATE INDEX rating_snapshots_general_leaderboard_idx
    ON rating_snapshots (sport, format, rating DESC, matches_played DESC)
    WHERE scope_type = 'general';
CREATE INDEX rating_snapshots_group_leaderboard_idx
    ON rating_snapshots (group_id, sport, format, rating DESC, matches_played DESC)
    WHERE scope_type = 'group';

CREATE TABLE fraud_flags (
    id uuid PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES users (id),
    flag_type text NOT NULL
        CONSTRAINT fraud_flags_flag_type_check
        CHECK (flag_type IN ('opponent_concentration', 'fast_rating_gain')),
    related_match_ids jsonb NOT NULL DEFAULT '[]'::jsonb
        CONSTRAINT fraud_flags_related_match_ids_array_check
        CHECK (jsonb_typeof(related_match_ids) = 'array'),
    details jsonb NOT NULL DEFAULT '{}'::jsonb
        CONSTRAINT fraud_flags_details_object_check
        CHECK (jsonb_typeof(details) = 'object'),
    status text NOT NULL DEFAULT 'open'
        CONSTRAINT fraud_flags_status_check
        CHECK (status IN ('open', 'dismissed', 'actioned')),
    reviewed_by uuid REFERENCES users (id),
    reviewed_at timestamptz,
    notes text,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX fraud_flags_one_open_per_user_type
    ON fraud_flags (user_id, flag_type)
    WHERE status = 'open';
CREATE INDEX fraud_flags_status_created_at_idx ON fraud_flags (status, created_at DESC);
CREATE INDEX fraud_flags_user_id_created_at_idx ON fraud_flags (user_id, created_at DESC);

DROP INDEX matches_rating_unapplied_idx;
DELETE FROM match_events WHERE type NOT IN (
    'created', 'shared', 'joined', 'submitted', 'confirmed', 'disputed',
    'voided', 'edited', 'general_excluded', 'general_reinstated'
);
ALTER TABLE match_events DROP CONSTRAINT match_events_type_check;
ALTER TABLE match_events ADD CONSTRAINT match_events_type_check
    CHECK (type IN (
        'created', 'shared', 'joined', 'submitted', 'confirmed', 'disputed',
        'voided', 'edited', 'general_excluded', 'general_reinstated'
    ));
ALTER TABLE matches DROP CONSTRAINT matches_state_check;
ALTER TABLE matches ADD CONSTRAINT matches_state_check
    CHECK (state IN ('open', 'expired', 'pending', 'valid', 'disputed', 'voided'));
ALTER TABLE matches
    DROP COLUMN rating_applied_at,
    DROP COLUMN confirmed_at,
    DROP COLUMN confirmed_by,
    DROP COLUMN friendly,
    ADD COLUMN general_excluded boolean NOT NULL DEFAULT false;
ALTER TABLE matches ALTER COLUMN group_id DROP NOT NULL;

ALTER TABLE users
    DROP COLUMN timezone,
    ADD COLUMN leaderboard_opt_in boolean NOT NULL DEFAULT false,
    ADD COLUMN general_board_status text NOT NULL DEFAULT 'eligible'
        CONSTRAINT users_general_board_status_check
        CHECK (general_board_status IN ('eligible', 'hidden', 'banned')),
    ADD COLUMN is_platform_admin boolean NOT NULL DEFAULT false;
