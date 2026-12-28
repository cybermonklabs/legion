-- 20261225135946_issues_key_has_project_prefix.up.sql — the database refuses an update that leaves
-- an issue's key outside its project's key.
--
-- Why it exists. An issue's key is its project's key, a hyphen and its number, and the /api/v2
-- issue list rests on that: its roots= reads a parent's project from the parent's key, through
-- v2_cut_roots and the index issues_cross_parents, and reads no parent row. The create path makes
-- the key at the insert from the project's key and its next_number, so only a later write can
-- break the rule. The issuecolumns code rule refuses a write it reads that changes a key or a
-- project_key, but a statement it does not read can still break the rule, so the database judges
-- every such update.
--
-- The trigger. Before an update whose SET list names key or project_key, the row trigger raises
-- check_violation when the key's part before its first hyphen is not the row's project_key. An
-- insert runs no trigger function, and neither does an event append, which sets neither column, so
-- its update of issues stays heap-only. The trigger is ENABLE ALWAYS, so a write under
-- session_replication_role = replica is judged too; only `alter table issues disable trigger`
-- turns it off. Every name in the body is written with its schema, since a trigger runs under the
-- caller's search_path.
--
-- What it locks. create trigger and enable always trigger take SHARE ROW EXCLUSIVE on issues and
-- hold it to the commit: a read of issues waits for nothing, and a write of an issue waits for the
-- migration to commit, under a 500 ms lock_timeout, so the migration gives up before it holds back
-- writers behind an open write and the runner applies it again. The check then reads every issue
-- in the same transaction, under that lock, and refuses to finish where a stored issue breaks the
-- rule, so no database records this version while it holds such an issue.
set local lock_timeout = '500ms';

create function public.issues_key_has_project_prefix() returns trigger
  language plpgsql as $$
begin
  if split_part(new.key, '-', 1) is distinct from new.project_key then
    raise exception 'the issue key % does not begin with its project key %', new.key, new.project_key
      using errcode = 'check_violation', constraint = 'issues_key_has_project_prefix';
  end if;
  return new;
end
$$;

create trigger issues_key_has_project_prefix before update of key, project_key on public.issues
  for each row execute function public.issues_key_has_project_prefix();
alter table public.issues enable always trigger issues_key_has_project_prefix;

do $$
declare
  broken text;
begin
  select key into broken from public.issues where split_part(key, '-', 1) is distinct from project_key limit 1;
  if found then
    raise exception 'the stored issue % does not begin with its project key: move it to a key of its project before this migration', broken
      using errcode = 'check_violation', constraint = 'issues_key_has_project_prefix';
  end if;
end
$$;

insert into public.server_processes (instance, owner_lock_protocol) values ('00000000-0000-4000-8000-000000000001', 1);
delete from public.server_processes where instance = '00000000-0000-4000-8000-000000000001';
