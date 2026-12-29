-- 20261224234619_kept_expiry_envelope_comments.up.sql
--
-- comment_deliveries.kept_expiry_envelope_id: the envelope of the kept copy whose expiry failed
-- this attempt, written in the statement that fails it (the outbox's expiry settle, or the API's
-- settle of an attempt whose copy the outbox has already read ended). Expiry clears the public
-- envelope_id, so the page offers Retry; this column keeps the copy, so a later confirmed forward
-- of that same copy can settle the attempt sent. Null on every other attempt.
--
-- Its own migration, apart from message_deliveries' (20261224234620): GET /api/v1/agents/known
-- reads message_deliveries and then comment_deliveries in one statement, so a migration that held
-- one of the two ACCESS EXCLUSIVE while it waited for the other could deadlock with it. This one
-- locks comment_deliveries alone.
--
-- The column is nullable with no default, so the statement writes the catalog alone and rewrites
-- no row. The release before names its columns in every write and reads no such column, so it
-- runs over this schema unchanged, and rolling back past it is an image rollback alone.
alter table comment_deliveries add column kept_expiry_envelope_id text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (kept_expiry_envelope_id) on public.comment_deliveries to dispatch_reader;
  end if;
end
$$;
