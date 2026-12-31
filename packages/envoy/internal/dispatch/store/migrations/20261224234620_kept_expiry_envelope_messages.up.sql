-- 20261224234620_kept_expiry_envelope_messages.up.sql
--
-- message_deliveries.kept_expiry_envelope_id: what comment_deliveries.kept_expiry_envelope_id is
-- for a targeted message's attempt (20261224234619_kept_expiry_envelope_comments).
--
-- Its own migration, so no migration holds comment_deliveries while it waits for
-- message_deliveries: GET /api/v1/agents/known reads the two in the other order in one statement.
--
-- The column is nullable with no default, so the statement writes the catalog alone and rewrites
-- no row. It takes message_deliveries ACCESS EXCLUSIVE, which it holds until the migration's
-- transaction commits, and waits at most 3 s for that lock behind a holder (lock_timeout), as
-- 20261224234619_kept_expiry_envelope_comments does for comment_deliveries. The release before
-- names its columns in every write and reads no such column, so it runs over this schema
-- unchanged, and rolling back past it is an image rollback alone.
set local lock_timeout = '3s';
alter table message_deliveries add column kept_expiry_envelope_id text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (kept_expiry_envelope_id) on public.message_deliveries to dispatch_reader;
  end if;
end
$$;
