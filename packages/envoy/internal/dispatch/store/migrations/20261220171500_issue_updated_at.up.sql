-- 20261220171500_issue_updated_at.up.sql
--
-- issue_updated_at holds each issue's updated_at beside its key, one row for each issue, so that a
-- first page of a continued /api/v2 issue list with an updated_at window (updated_from=,
-- updated_to=) reads its list in order by an index-only walk of issues_list_order or
-- issues_project_list_order and tests each key against this narrow table's matching keys, hashed
-- once, instead of reading every issue's heap row for updated_at (dispatch://INFRA-7641/spec).
--
-- The table has no index on updated_at, and the indexes of issues do not change, so the event
-- append's update of issues stays heap-only as before, and this table's own update of updated_at,
-- which no index of it covers, can be heap-only too: fillfactor 90 leaves each page room for it.
--
-- A row trigger on issues keeps the table, not the code that writes issues, because during a
-- rolling release the build before this one writes issues too. It writes an issue's row on its
-- insert, and on every update that changes updated_at or key, as an upsert by the new key that
-- changes nothing where the stored updated_at is already the new one. An update that changes the
-- key deletes the row of the old key first, so the issue keeps exactly one row whichever runs
-- first of this trigger and the foreign key's on update cascade. The foreign key's on delete
-- cascade removes the row with its issue.
--
-- create trigger takes SHARE ROW EXCLUSIVE on issues, which holds every write of an issue back
-- until this migration's transaction commits, so the fill below reads issues with no write between
-- the trigger and the fill, and no issue is left without its row.
create table issue_updated_at (
  key text primary key references issues (key) on delete cascade on update cascade,
  updated_at timestamptz not null
) with (fillfactor = 90);

create function issues_issue_updated_at() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' and old.key is distinct from new.key then
    delete from issue_updated_at where key = old.key;
  end if;
  insert into issue_updated_at as u (key, updated_at) values (new.key, new.updated_at)
  on conflict (key) do update set updated_at = excluded.updated_at
    where u.updated_at is distinct from excluded.updated_at;
  return null;
end;
$$;

create trigger issues_issue_updated_at_insert
  after insert on issues
  for each row
  execute function issues_issue_updated_at();

create trigger issues_issue_updated_at_update
  after update on issues
  for each row
  when (old.updated_at is distinct from new.updated_at or old.key is distinct from new.key)
  execute function issues_issue_updated_at();

insert into issue_updated_at (key, updated_at)
select key, updated_at from issues;
