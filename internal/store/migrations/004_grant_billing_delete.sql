-- Two more switches on a connection's selection, both off for existing grants:
-- billing_enabled lets the connection read credits, consumption and invoices;
-- delete_enabled lets a read-write connection delete applications and add-ons.
-- Existing connections keep their current reach until their owner reconnects and ticks them.

ALTER TABLE grants ADD COLUMN billing_enabled INTEGER NOT NULL DEFAULT 0 CHECK (billing_enabled IN (0, 1));
ALTER TABLE grants ADD COLUMN delete_enabled INTEGER NOT NULL DEFAULT 0 CHECK (delete_enabled IN (0, 1));
