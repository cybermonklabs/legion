-- 20270102040954_event_recipients_holder.up.sql
--
-- event_recipients.holder is the session that an event's copy for a role reached: the holder the outbox
-- forwarded it to, or the one the role service named (recordBatch). Only a role's row has one, and only
-- where the copy reached a session; it is null for a copy kept for the role's next holder, skipped, not
-- reached, or reached before this release. The first record that names a session keeps it.
--
-- A take-back of an answer reaches this session as well as the role, whoever holds the role by then
-- (recipients.AnswerReached). Where the row names no session, the take-back goes to the role alone, as
-- it did before this release.
--
-- Expand only: a column with no default, which rewrites no row. A build before this one names the columns
-- that it writes and reads none of this one, so rolling back past this migration is an image rollback alone.
set local lock_timeout = '500ms';

alter table public.event_recipients add column holder text;

do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (holder) on public.event_recipients to dispatch_reader;
end
$$;
