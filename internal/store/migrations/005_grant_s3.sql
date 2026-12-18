-- Three more switches on a connection's selection, all off for existing grants:
-- s3_list_enabled lets the connection list the buckets and objects of a selected Cellar add-on;
-- s3_get_enabled lets it read an object's metadata and get a download link;
-- s3_write_enabled lets a read-write connection delete objects and get an upload link.
-- Existing connections keep their current reach until their owner reconnects and ticks them.

ALTER TABLE grants ADD COLUMN s3_list_enabled INTEGER NOT NULL DEFAULT 0 CHECK (s3_list_enabled IN (0, 1));
ALTER TABLE grants ADD COLUMN s3_get_enabled INTEGER NOT NULL DEFAULT 0 CHECK (s3_get_enabled IN (0, 1));
ALTER TABLE grants ADD COLUMN s3_write_enabled INTEGER NOT NULL DEFAULT 0 CHECK (s3_write_enabled IN (0, 1));
