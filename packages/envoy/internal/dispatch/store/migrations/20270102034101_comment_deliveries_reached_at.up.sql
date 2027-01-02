-- 20270102034101_comment_deliveries_reached_at.up.sql: comment_deliveries.reached_at says when an attempt reached the
-- session that it names, and is null where no record says that it did.
--
-- An attempt that reached its session can fail later, as where the harness answers that it did not take the post. So
-- state does not say it, and nothing takes the mark back. The trigger sets it in each write, also of a build that does
-- not know the column: where the attempt names a session and is sent or queued, or where that session is the author of
-- its error. An attempt that waits for somebody to take a role names no session and gets no mark. An attempt that stood
-- as sent or queued before this file takes its own time, because its next write can be the one that fails it.
--
-- The trigger names the columns that it reads, without error_author, which no write sets without state. The key fill
-- writes that column, and it stops before a trigger that it did not expect.
--
-- The column has no default and adds no row version. It takes ACCESS EXCLUSIVE on comment_deliveries, for a change of
-- the catalog alone.
set local lock_timeout = '500ms';

alter table public.comment_deliveries add column reached_at timestamptz;

create function public.comment_deliveries_reached() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
  new.reached_at := coalesce(old.reached_at, new.reached_at, case
    when old.session_id is not null and old.state in ('sent', 'queued') then old.created_at
    when new.session_id is not null and (new.state in ('sent', 'queued')
      or new.error_author ->> 'kind' = 'session' and new.error_author ->> 'id' = new.session_id) then now()
  end);
  return new;
end;
$$;

revoke execute on function public.comment_deliveries_reached() from public;

create trigger comment_deliveries_reached
  before insert or update of state, session_id, reached_at on public.comment_deliveries
  for each row
  execute function public.comment_deliveries_reached();

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (reached_at) on public.comment_deliveries to dispatch_reader;
  end if;
end
$$;
