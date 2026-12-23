-- Revisioned match snapshots for SSE streams and removal of public share links.
-- Pre-launch cutover (ADR 0047): no deployed API reads share_token, so the
-- additive revision column and dropping share_token land in one migration.

ALTER TABLE matches
    ADD COLUMN revision bigint NOT NULL DEFAULT 1
        CONSTRAINT matches_revision_positive_check CHECK (revision > 0);

ALTER TABLE matches DROP CONSTRAINT matches_share_token_nonempty_check;
ALTER TABLE matches DROP CONSTRAINT matches_share_token_key;
ALTER TABLE matches DROP COLUMN share_token;

---- create above / drop below ----

ALTER TABLE matches ADD COLUMN share_token text;
UPDATE matches
SET share_token = md5(id::text || ':' || random()::text)
WHERE share_token IS NULL;
ALTER TABLE matches ALTER COLUMN share_token SET NOT NULL;
ALTER TABLE matches ADD CONSTRAINT matches_share_token_key UNIQUE (share_token);
ALTER TABLE matches
    ADD CONSTRAINT matches_share_token_nonempty_check
    CHECK (char_length(share_token) > 0);

ALTER TABLE matches DROP CONSTRAINT matches_revision_positive_check;
ALTER TABLE matches DROP COLUMN revision;
