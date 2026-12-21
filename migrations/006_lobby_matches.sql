-- Matches are lobbies: every match has a share token from creation and there
-- is no guest concept.

-- Existing matches get an opaque conflict-free token before the column becomes
-- required. New matches always receive an application-generated token.
ALTER TABLE matches ADD COLUMN share_token text;
UPDATE matches
SET share_token = md5(id::text || ':' || random()::text)
WHERE share_token IS NULL;
ALTER TABLE matches ALTER COLUMN share_token SET NOT NULL;
ALTER TABLE matches ADD CONSTRAINT matches_share_token_key UNIQUE (share_token);
ALTER TABLE matches
    ADD CONSTRAINT matches_share_token_nonempty_check
    CHECK (char_length(share_token) > 0);

-- Guests are gone. Membership at join time is still snapshotted on the row.
ALTER TABLE match_participants DROP CONSTRAINT match_participants_guest_snapshot_check;
ALTER TABLE match_participants DROP COLUMN is_guest;

---- create above / drop below ----

ALTER TABLE match_participants ADD COLUMN is_guest boolean;
UPDATE match_participants SET is_guest = NOT group_member_at_play;
ALTER TABLE match_participants ALTER COLUMN is_guest SET NOT NULL;
ALTER TABLE match_participants
    ADD CONSTRAINT match_participants_guest_snapshot_check
    CHECK (is_guest = NOT group_member_at_play);

ALTER TABLE matches DROP CONSTRAINT matches_share_token_nonempty_check;
ALTER TABLE matches DROP CONSTRAINT matches_share_token_key;
ALTER TABLE matches DROP COLUMN share_token;
