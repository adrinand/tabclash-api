-- Accounts and groups: users, identities, sessions, merge tokens, groups,
-- memberships, and invites.

CREATE TABLE users (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    avatar text,
    email text,
    leaderboard_opt_in boolean NOT NULL DEFAULT false,
    general_board_status text NOT NULL DEFAULT 'eligible'
        CONSTRAINT users_general_board_status_check
        CHECK (general_board_status IN ('eligible', 'hidden', 'banned')),
    is_platform_admin boolean NOT NULL DEFAULT false,
    deleted_at timestamptz
);

CREATE UNIQUE INDEX users_email_key ON users (email) WHERE email IS NOT NULL;

CREATE TABLE identities (
    id uuid PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    provider text NOT NULL
        CONSTRAINT identities_provider_check
        CHECK (provider IN ('google', 'slack')),
    subject text NOT NULL,
    CONSTRAINT identities_provider_subject_key UNIQUE (provider, subject)
);

CREATE INDEX identities_user_id_idx ON identities (user_id);

CREATE TABLE sessions (
    id bytea PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT sessions_id_length_check CHECK (octet_length(id) = 32),
    CONSTRAINT sessions_expiry_check CHECK (expires_at > created_at)
);

CREATE INDEX sessions_user_id_idx ON sessions (user_id);
CREATE INDEX sessions_expires_at_idx ON sessions (expires_at);

CREATE TABLE merge_tokens (
    id uuid PRIMARY KEY,
    token_hash bytea NOT NULL,
    provider text NOT NULL
        CONSTRAINT merge_tokens_provider_check
        CHECK (provider IN ('google', 'slack')),
    subject text NOT NULL,
    target_user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT merge_tokens_token_hash_key UNIQUE (token_hash),
    CONSTRAINT merge_tokens_token_hash_length_check CHECK (octet_length(token_hash) = 32),
    CONSTRAINT merge_tokens_expiry_check CHECK (expires_at > created_at)
);

CREATE INDEX merge_tokens_target_user_id_idx ON merge_tokens (target_user_id);
CREATE INDEX merge_tokens_expires_at_idx ON merge_tokens (expires_at);

CREATE TABLE groups (
    id uuid PRIMARY KEY,
    created_by uuid NOT NULL REFERENCES users (id),
    name text NOT NULL,
    description text NOT NULL DEFAULT '',
    settings jsonb NOT NULL DEFAULT '{}'::jsonb,
    deleted_at timestamptz,
    CONSTRAINT groups_settings_object_check CHECK (jsonb_typeof(settings) = 'object')
);

CREATE INDEX groups_created_by_idx ON groups (created_by);

CREATE TABLE memberships (
    user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    group_id uuid NOT NULL REFERENCES groups (id) ON DELETE CASCADE,
    role text NOT NULL
        CONSTRAINT memberships_role_check
        CHECK (role IN ('owner', 'admin', 'member')),
    joined_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, group_id)
);

CREATE UNIQUE INDEX memberships_one_owner_per_group ON memberships (group_id) WHERE role = 'owner';
CREATE INDEX memberships_group_id_idx ON memberships (group_id);

CREATE TABLE invites (
    id uuid PRIMARY KEY,
    group_id uuid NOT NULL REFERENCES groups (id) ON DELETE CASCADE,
    created_by uuid NOT NULL REFERENCES users (id),
    token text NOT NULL,
    active boolean NOT NULL DEFAULT true,
    CONSTRAINT invites_token_key UNIQUE (token),
    CONSTRAINT invites_token_nonempty_check CHECK (char_length(token) > 0)
);

CREATE INDEX invites_group_id_idx ON invites (group_id);

---- create above / drop below ----

DROP TABLE IF EXISTS invites;
DROP TABLE IF EXISTS memberships;
DROP TABLE IF EXISTS groups;
DROP TABLE IF EXISTS merge_tokens;
DROP TABLE IF EXISTS sessions;
DROP TABLE IF EXISTS identities;
DROP TABLE IF EXISTS users;
