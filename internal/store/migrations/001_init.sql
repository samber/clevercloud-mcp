-- Times are Unix seconds (UTC). Secrets are stored only as crypto.Keyring ciphertext.
-- Foreign keys have no ON DELETE action: Store.DeleteUser removes child rows
-- explicitly in one transaction, and the keys reject any row it would orphan.
-- The authorization server's own tables come from its migrations (mcpauth/*.sql),
-- which run before this file.

CREATE TABLE users (
    id           TEXT    PRIMARY KEY,
    clever_id    TEXT    NOT NULL UNIQUE,
    created_at   INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL
) STRICT;

CREATE INDEX users_last_seen_at ON users (last_seen_at);

CREATE TABLE clever_tokens (
    user_id    TEXT    PRIMARY KEY REFERENCES users (id),
    token_ct   BLOB    NOT NULL,
    secret_ct  BLOB    NOT NULL,
    -- Active key id at write time; rekey reads the ciphertext header, not this column.
    key_id     TEXT    NOT NULL,
    updated_at INTEGER NOT NULL
) STRICT;
