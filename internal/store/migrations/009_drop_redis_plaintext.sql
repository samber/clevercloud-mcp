-- Plain text for Redis is covered by the operator setting --db-accept-self-signed,
-- not by a per-connection switch: the column added by 007 is not used.

ALTER TABLE grants DROP COLUMN redis_plaintext;
