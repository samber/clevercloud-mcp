-- Database switches of a connection's selection: per engine, whether the connection
-- may query the data inside the add-ons it can reach (read) and change it (write).
-- All off for existing grants: their owner reconnects and ticks them. A write
-- switch is only valid with its read switch on, which the CHECKs enforce.

ALTER TABLE grants ADD COLUMN postgres_read  INTEGER NOT NULL DEFAULT 0 CHECK (postgres_read IN (0, 1));
ALTER TABLE grants ADD COLUMN postgres_write INTEGER NOT NULL DEFAULT 0 CHECK (postgres_write IN (0, 1) AND (postgres_write = 0 OR postgres_read = 1));
ALTER TABLE grants ADD COLUMN mysql_read     INTEGER NOT NULL DEFAULT 0 CHECK (mysql_read IN (0, 1));
ALTER TABLE grants ADD COLUMN mysql_write    INTEGER NOT NULL DEFAULT 0 CHECK (mysql_write IN (0, 1) AND (mysql_write = 0 OR mysql_read = 1));
ALTER TABLE grants ADD COLUMN redis_read     INTEGER NOT NULL DEFAULT 0 CHECK (redis_read IN (0, 1));
ALTER TABLE grants ADD COLUMN redis_write    INTEGER NOT NULL DEFAULT 0 CHECK (redis_write IN (0, 1) AND (redis_write = 0 OR redis_read = 1));
