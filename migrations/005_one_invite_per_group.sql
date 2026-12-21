-- Each group has one invite token, created with the group. Regenerating
-- replaces the token in place; disabling deletes the row. A token is an opaque
-- random string, never the group id.

-- Inactive links must be discarded rather than kept as the survivor:
-- dropping the active flag below would otherwise make them redeemable again.
DELETE FROM invites
WHERE NOT active;

DELETE FROM invites
WHERE token NOT IN (
    SELECT DISTINCT ON (group_id) token
    FROM invites
    ORDER BY group_id, token
);

DROP INDEX invites_group_id_idx;
ALTER TABLE invites DROP CONSTRAINT invites_pkey;
ALTER TABLE invites DROP COLUMN id;
ALTER TABLE invites DROP COLUMN active;
ALTER TABLE invites ADD PRIMARY KEY (group_id);

---- create above / drop below ----

ALTER TABLE invites DROP CONSTRAINT invites_pkey;
ALTER TABLE invites ADD COLUMN id uuid;
UPDATE invites SET id = gen_random_uuid();
ALTER TABLE invites ALTER COLUMN id SET NOT NULL;
ALTER TABLE invites ADD COLUMN active boolean NOT NULL DEFAULT true;
ALTER TABLE invites ADD PRIMARY KEY (id);
CREATE INDEX invites_group_id_idx ON invites (group_id);
