-- Opt-in TLS relaxations of a connection, both off for existing grants (their owner
-- reconnects and ticks them):
--   redis_plaintext:  a Redis add-on that offers no TLS may be reached in plain text.
--   accept_self_signed: PostgreSQL and MySQL keep TLS but the add-on's certificate is
--                       not verified (Clever Cloud add-on hosts only, enforced in code).
-- Each is only valid with the engine switch it relaxes, which the CHECKs enforce.

ALTER TABLE grants ADD COLUMN redis_plaintext INTEGER NOT NULL DEFAULT 0 CHECK (redis_plaintext IN (0, 1) AND (redis_plaintext = 0 OR redis_read = 1));
ALTER TABLE grants ADD COLUMN accept_self_signed INTEGER NOT NULL DEFAULT 0 CHECK (accept_self_signed IN (0, 1) AND (accept_self_signed = 0 OR postgres_read = 1 OR mysql_read = 1));
