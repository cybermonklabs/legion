-- Public failed envelopes must stay null so an expired role delivery remains retryable.
-- Only expiry writes this private copy identity; a later confirmed forward can then correct
-- that failure without reopening an unrelated failure. Older builds ignore these nullable
-- columns, so rollback needs no schema change. Existing failures cannot be correlated safely
-- and are not backfilled.
lock table comment_deliveries, message_deliveries in access exclusive mode;

alter table comment_deliveries add column kept_expiry_envelope_id text;
alter table message_deliveries add column kept_expiry_envelope_id text;
