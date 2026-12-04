-- One grant per (user, client): the selection a user made when connecting a client.
-- Foreign keys have no ON DELETE action (as in 001_init.sql): the Store removes
-- grant_items explicitly before their grant, in the same transaction, and the
-- keys reject any row that would be orphaned.

CREATE TABLE grants (
    user_id         TEXT    NOT NULL REFERENCES users (id),
    client_id       TEXT    NOT NULL,
    access          TEXT    NOT NULL CHECK (access IN ('read', 'write')),
    org_mode        TEXT    NOT NULL CHECK (org_mode IN ('all', 'only')),
    resource_mode   TEXT    NOT NULL CHECK (resource_mode IN ('all', 'only')),
    metrics_enabled INTEGER NOT NULL CHECK (metrics_enabled IN (0, 1)),
    created_at      INTEGER NOT NULL,
    PRIMARY KEY (user_id, client_id)
) STRICT;

CREATE INDEX grants_client_id ON grants (client_id);

CREATE TABLE grant_items (
    user_id    TEXT    NOT NULL,
    client_id  TEXT    NOT NULL,
    kind       TEXT    NOT NULL CHECK (kind IN ('org', 'app', 'addon')),
    item_id    TEXT    NOT NULL,
    -- Position in the saved list, so reads return the input order.
    position   INTEGER NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (user_id, client_id, kind, item_id),
    FOREIGN KEY (user_id, client_id) REFERENCES grants (user_id, client_id)
) STRICT;
