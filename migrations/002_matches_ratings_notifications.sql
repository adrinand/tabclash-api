-- Matches, verification log, derived rating tables, fraud flags, Slack
-- connections, and notifications.

CREATE TABLE matches (
    id uuid PRIMARY KEY,
    group_id uuid REFERENCES groups (id) ON DELETE CASCADE,
    created_by uuid NOT NULL REFERENCES users (id),
    submitted_by uuid REFERENCES users (id),
    sport text NOT NULL
        CONSTRAINT matches_sport_check
        CHECK (sport IN ('foosball', 'table_tennis')),
    format text NOT NULL
        CONSTRAINT matches_format_check
        CHECK (format IN ('singles', 'doubles')),
    state text NOT NULL DEFAULT 'open'
        CONSTRAINT matches_state_check
        CHECK (state IN ('open', 'expired', 'pending', 'valid', 'disputed', 'voided')),
    best_of integer NOT NULL
        CONSTRAINT matches_best_of_check
        CHECK (best_of > 0 AND best_of % 2 = 1),
    score jsonb,
    submitted_at timestamptz,
    valid_at timestamptz,
    general_excluded boolean NOT NULL DEFAULT false,
    season_id uuid,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT matches_score_check CHECK (
        score IS NULL OR CASE
            WHEN jsonb_typeof(score) = 'object'
                AND jsonb_typeof(score -> 'final') = 'array'
                AND jsonb_array_length(score -> 'final') = 2
            THEN jsonb_typeof(score -> 'final' -> 0) = 'number'
                AND jsonb_typeof(score -> 'final' -> 1) = 'number'
            ELSE false
        END
    )
);

CREATE INDEX matches_group_id_created_at_idx ON matches (group_id, created_at DESC);
CREATE INDEX matches_sport_format_state_idx ON matches (sport, format, state);
CREATE INDEX matches_state_created_at_idx ON matches (state, created_at);
CREATE INDEX matches_state_submitted_at_idx ON matches (state, submitted_at);
CREATE INDEX matches_state_valid_at_idx ON matches (state, valid_at);

CREATE TABLE match_participants (
    match_id uuid NOT NULL REFERENCES matches (id) ON DELETE CASCADE,
    user_id uuid NOT NULL REFERENCES users (id),
    side text NOT NULL
        CONSTRAINT match_participants_side_check
        CHECK (side IN ('A', 'B')),
    accepted_at timestamptz,
    is_guest boolean NOT NULL,
    group_member_at_play boolean NOT NULL,
    PRIMARY KEY (match_id, user_id),
    CONSTRAINT match_participants_guest_snapshot_check
        CHECK (is_guest = NOT group_member_at_play)
);

CREATE INDEX match_participants_user_id_idx ON match_participants (user_id);

CREATE TABLE match_events (
    id uuid PRIMARY KEY,
    match_id uuid NOT NULL REFERENCES matches (id) ON DELETE CASCADE,
    actor_id uuid REFERENCES users (id),
    type text NOT NULL
        CONSTRAINT match_events_type_check
        CHECK (type IN (
            'created', 'shared', 'joined', 'submitted', 'confirmed',
            'disputed', 'voided', 'edited', 'general_excluded',
            'general_reinstated'
        )),
    data jsonb NOT NULL DEFAULT '{}'::jsonb
        CONSTRAINT match_events_data_object_check
        CHECK (jsonb_typeof(data) = 'object'),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX match_events_match_id_created_at_idx ON match_events (match_id, created_at, id);

CREATE TABLE group_rating_seeds (
    user_id uuid NOT NULL REFERENCES users (id),
    group_id uuid NOT NULL REFERENCES groups (id) ON DELETE CASCADE,
    sport text NOT NULL
        CONSTRAINT group_rating_seeds_sport_check
        CHECK (sport IN ('foosball', 'table_tennis')),
    format text NOT NULL
        CONSTRAINT group_rating_seeds_format_check
        CHECK (format IN ('singles', 'doubles')),
    seed integer NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, group_id, sport, format)
);

CREATE INDEX group_rating_seeds_group_idx ON group_rating_seeds (group_id, sport, format);

CREATE TABLE rating_snapshots (
    id uuid PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES users (id),
    scope_type text NOT NULL
        CONSTRAINT rating_snapshots_scope_type_check
        CHECK (scope_type IN ('general', 'group')),
    group_id uuid REFERENCES groups (id) ON DELETE CASCADE,
    sport text NOT NULL
        CONSTRAINT rating_snapshots_sport_check
        CHECK (sport IN ('foosball', 'table_tennis')),
    format text NOT NULL
        CONSTRAINT rating_snapshots_format_check
        CHECK (format IN ('singles', 'doubles')),
    rating integer NOT NULL,
    matches_played integer NOT NULL DEFAULT 0
        CONSTRAINT rating_snapshots_matches_played_check
        CHECK (matches_played >= 0),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT rating_snapshots_scope_check CHECK (
        (scope_type = 'general' AND group_id IS NULL)
        OR (scope_type = 'group' AND group_id IS NOT NULL)
    )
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

CREATE TABLE rating_changes (
    id uuid PRIMARY KEY,
    match_id uuid NOT NULL REFERENCES matches (id) ON DELETE CASCADE,
    user_id uuid NOT NULL REFERENCES users (id),
    scope_type text NOT NULL
        CONSTRAINT rating_changes_scope_type_check
        CHECK (scope_type IN ('general', 'group')),
    group_id uuid REFERENCES groups (id) ON DELETE CASCADE,
    sport text NOT NULL
        CONSTRAINT rating_changes_sport_check
        CHECK (sport IN ('foosball', 'table_tennis')),
    format text NOT NULL
        CONSTRAINT rating_changes_format_check
        CHECK (format IN ('singles', 'doubles')),
    before integer NOT NULL,
    after integer NOT NULL,
    weight numeric NOT NULL DEFAULT 1.0
        CONSTRAINT rating_changes_weight_check
        CHECK (weight > 0),
    weight_reason text,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT rating_changes_scope_check CHECK (
        (scope_type = 'general' AND group_id IS NULL)
        OR (scope_type = 'group' AND group_id IS NOT NULL)
    ),
    CONSTRAINT rating_changes_weight_reason_check CHECK (
        (scope_type = 'general' AND weight_reason IS NOT NULL AND char_length(btrim(weight_reason)) > 0)
        OR (scope_type = 'group' AND weight_reason IS NULL)
    )
);

CREATE INDEX rating_changes_match_id_idx ON rating_changes (match_id);
CREATE INDEX rating_changes_user_scope_idx
    ON rating_changes (user_id, scope_type, group_id, sport, format, created_at);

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

CREATE TABLE slack_connections (
    id uuid PRIMARY KEY,
    group_id uuid NOT NULL REFERENCES groups (id) ON DELETE CASCADE,
    workspace_id text NOT NULL,
    channel_id text NOT NULL,
    tokens bytea NOT NULL
        CONSTRAINT slack_connections_tokens_nonempty_check
        CHECK (octet_length(tokens) > 0),
    CONSTRAINT slack_connections_group_id_key UNIQUE (group_id)
);

CREATE TABLE notifications (
    id uuid PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES users (id),
    match_id uuid REFERENCES matches (id) ON DELETE CASCADE,
    type text NOT NULL,
    channel text NOT NULL
        CONSTRAINT notifications_channel_check
        CHECK (channel IN ('in_app', 'slack')),
    status text NOT NULL DEFAULT 'pending'
        CONSTRAINT notifications_status_check
        CHECK (status IN ('pending', 'sent', 'failed')),
    created_at timestamptz NOT NULL DEFAULT now(),
    read_at timestamptz
);

CREATE INDEX notifications_user_id_created_at_idx ON notifications (user_id, created_at DESC);
CREATE INDEX notifications_match_id_idx ON notifications (match_id);

---- create above / drop below ----

DROP TABLE IF EXISTS notifications;
DROP TABLE IF EXISTS slack_connections;
DROP TABLE IF EXISTS fraud_flags;
DROP TABLE IF EXISTS rating_changes;
DROP TABLE IF EXISTS rating_snapshots;
DROP TABLE IF EXISTS group_rating_seeds;
DROP TABLE IF EXISTS match_events;
DROP TABLE IF EXISTS match_participants;
DROP TABLE IF EXISTS matches;
