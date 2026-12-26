-- 20261224163837_issues_never_appended.up.sql — the keys of the issues whose last_seq is 0, kept
-- by triggers on issues.
--
-- Why it exists. The /api/v2 issue list's unread=true walks the list-order index and leaves out
-- the issues its reader's marks say are read, reading no issue's last_seq, which no index of
-- issues may hold since every event append writes it. main's text answers an issue with no mark
-- as unread only while its last_seq is above 0, and an issue at 0 is unread to no reader, marked
-- or not. Writers that insert issues with no event leave issues at 0 (seeds, fixtures and the
-- card measurement's corpus), so unread=true leaves out this table's keys too, which keeps it
-- exact.
--
-- The triggers. After an insert of an issue at last_seq 0, after an update whose key changed or
-- whose last_seq left or reached 0, and after a delete of an issue at 0, each row's trigger
-- removes the key the row leaves and adds the key it holds while its last_seq is 0; after a
-- truncate of issues the table is truncated. The column list and the when clause together keep
-- an append whose last_seq goes from one value above 0 to another from running any function or
-- queuing any event. The API create inserts an issue at last_seq 0 and appends its issue.created
-- in the same transaction, so each create writes one row of this table and that first append
-- deletes it before the commit; every later append runs no function. A write that sets last_seq back to 0 adds the
-- key again. The row triggers are ENABLE ALWAYS, so a write under
-- session_replication_role = replica keeps the table too; only `alter table issues disable
-- trigger` turns them off. Every name in the bodies is written with its schema, since a trigger
-- runs under the caller's search_path.
--
-- What it locks. Each create trigger and enable always trigger takes SHARE ROW EXCLUSIVE on
-- issues and holds it to the commit: a read of issues waits for nothing, and a write of an issue
-- waits for the migration to commit, under a 500 ms lock_timeout, so the migration gives up
-- before it holds back writers behind an open write and the runner applies it again. The fill
-- then reads every issue's last_seq in the same transaction, under that lock, so no write lands
-- between the triggers and the fill. An earlier release serving beside this build neither reads
-- nor writes the table, and the triggers keep it for that release's writes too.
set local lock_timeout = '500ms';

create table public.issues_never_appended (
  key text primary key
);

create function public.issues_never_appended_write() returns trigger
  language plpgsql as $$
begin
  if tg_op in ('UPDATE', 'DELETE') and old.last_seq = 0 then
    delete from public.issues_never_appended where key = old.key;
  end if;
  if tg_op in ('INSERT', 'UPDATE') and new.last_seq = 0 then
    insert into public.issues_never_appended (key) values (new.key) on conflict (key) do nothing;
  end if;
  return null;
end
$$;

create function public.issues_never_appended_truncate() returns trigger
  language plpgsql as $$
begin
  truncate public.issues_never_appended;
  return null;
end
$$;

create trigger issues_never_appended_insert after insert on public.issues
  for each row when (new.last_seq = 0) execute function public.issues_never_appended_write();
create trigger issues_never_appended_update after update of key, last_seq on public.issues
  for each row
  when ((old.last_seq = 0 or new.last_seq = 0)
        and (old.key is distinct from new.key or (old.last_seq = 0) is distinct from (new.last_seq = 0)))
  execute function public.issues_never_appended_write();
create trigger issues_never_appended_delete after delete on public.issues
  for each row when (old.last_seq = 0) execute function public.issues_never_appended_write();
create trigger issues_never_appended_truncate after truncate on public.issues
  for each statement execute function public.issues_never_appended_truncate();
alter table public.issues enable always trigger issues_never_appended_insert;
alter table public.issues enable always trigger issues_never_appended_update;
alter table public.issues enable always trigger issues_never_appended_delete;
alter table public.issues enable always trigger issues_never_appended_truncate;

insert into public.issues_never_appended (key)
select key from public.issues where last_seq = 0;
