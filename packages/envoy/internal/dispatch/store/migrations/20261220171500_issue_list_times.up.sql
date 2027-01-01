-- 20261220171500_issue_list_times.up.sql
--
-- issue_list_times holds each issue's updated_at and closed_at beside its key, one row for each
-- issue, so that a first page of a continued /api/v2 issue list with a window of either
-- (updated_from=, updated_to=, closed_from=, closed_to=) tests each key against this narrow
-- table instead of reading every issue's heap row for the time.
-- envoy-dispatch refill-issue-list-times (Store.RefillIssueListTimes) writes it again after writes
-- of issues that fired no trigger.
--
-- The table has no index on either time, and the indexes of issues do not change, so the event
-- append's update of issues stays heap-only as before, and this table's own update of a time,
-- which no index of it covers, can be heap-only too: fillfactor 90 leaves each page room for it.
--
-- A row trigger on issues keeps the table, not the code that writes issues, because during a
-- rolling release the build before this one writes issues too. It writes an issue's row on its
-- insert, and on every update that changes updated_at, closed_at or key, as an upsert by the new
-- key that changes nothing where the stored times are already the new ones. A close writes the
-- row twice: its status update moves updated_at and sets closed_at, and the close then stamps
-- closed_at again at the moment that statement runs, which fires the trigger once more. An update
-- that changes the key deletes the row of the old key first, so the issue keeps exactly one row
-- whichever runs first of this trigger and the foreign key's on update cascade. The foreign key's
-- on delete cascade removes the row with its issue. The function names the table's schema, since
-- a trigger function runs under its caller's search_path.
--
-- create trigger takes SHARE ROW EXCLUSIVE on issues, which holds every write of an issue back
-- until this migration's transaction commits, so the fill below reads issues with no write between
-- the trigger and the fill, and no issue is left without its row.
create table issue_list_times (
  key text primary key references issues (key) on delete cascade on update cascade,
  updated_at timestamptz not null,
  closed_at timestamptz
) with (fillfactor = 90);

create function issues_issue_list_times() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' and old.key is distinct from new.key then
    delete from public.issue_list_times where key = old.key;
  end if;
  insert into public.issue_list_times as t (key, updated_at, closed_at) values (new.key, new.updated_at, new.closed_at)
  on conflict (key) do update set updated_at = excluded.updated_at, closed_at = excluded.closed_at
    where t.updated_at is distinct from excluded.updated_at or t.closed_at is distinct from excluded.closed_at;
  return null;
end;
$$;

create trigger issues_issue_list_times_insert
  after insert on issues
  for each row
  execute function issues_issue_list_times();

create trigger issues_issue_list_times_update
  after update on issues
  for each row
  when (old.updated_at is distinct from new.updated_at or old.closed_at is distinct from new.closed_at
        or old.key is distinct from new.key)
  execute function issues_issue_list_times();

insert into issue_list_times (key, updated_at, closed_at)
select key, updated_at, closed_at from issues;
