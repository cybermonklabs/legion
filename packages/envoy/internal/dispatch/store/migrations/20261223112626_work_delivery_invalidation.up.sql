-- Keep the delivery set's last invalidating revision even when later decisions advance the work record.
ALTER TABLE work_delivery_sets ADD COLUMN invalidated_at_revision bigint;
