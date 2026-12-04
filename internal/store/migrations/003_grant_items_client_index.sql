-- Deleting a client's grants (DeleteClientGrants) and the daily orphan sweep
-- (DeleteOrphanGrants) select grant_items by client_id alone; the primary key
-- starts with user_id, so without this index both scan the table.
CREATE INDEX grant_items_client_id ON grant_items (client_id);
