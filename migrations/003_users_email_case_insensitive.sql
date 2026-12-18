-- Enforce case-insensitive uniqueness of user emails used for account
-- linking. Normalize existing emails first.

UPDATE users
SET email = lower(email)
WHERE email IS NOT NULL AND email <> lower(email);

DROP INDEX IF EXISTS users_email_key;

CREATE UNIQUE INDEX users_email_key
    ON users (lower(email))
    WHERE email IS NOT NULL;

---- create above / drop below ----

DROP INDEX IF EXISTS users_email_key;

CREATE UNIQUE INDEX users_email_key ON users (email) WHERE email IS NOT NULL;
