-- Accepting self-signed certificates is an operator setting (--db-accept-self-signed),
-- not a per-connection switch: the column added by 007 is not used.

ALTER TABLE grants DROP COLUMN accept_self_signed;
