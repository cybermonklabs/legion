-- 20261224090108_issue_folds.up.sql — each issue's key and title folded as q= reads them, in a
-- narrow table of their own, kept by triggers on issues.
--
-- Why it exists. The /api/v2 issue list's q= matches an issue whose folded key or folded title
-- holds the folded query (strpos over lower(... collate "und-x-icu"), the ASCII fold where the
-- text is ASCII). Folding at read time made every q read fold and scan the key and title of every
-- issue of its scope in the issues heap, whose rows are wide: at ten times production's issues a
-- q page took up to 555 ms on four cores. issue_folds holds only what that match reads, so a q
-- read scans a small table and joins it to the issues it keeps.
--
-- A row holds an issue's key, its project's key and its key and title folded by issue_fold, the
-- fold the q read applied at read time: the ASCII fold where the text is ASCII, ICU's lower() on
-- the rest. An upgrade of the ICU library the database server links can change ICU's fold, as it
-- can change the order of an ICU-collated index, so after such an upgrade the rows are folded
-- again, in the maintenance that rebuilds such indexes (the store's README gives the statement).
--
-- The triggers. After an insert of issues, after a delete, and after an update whose key, title
-- or project_key changed (the column list and the when clause both, so that an update that names
-- the title and leaves it as it was, and every append, which writes last_seq alone, fires none),
-- each row's trigger writes the row of the key it leaves and of the key it holds; after a truncate
-- of issues the table is truncated. The row triggers are ENABLE ALWAYS, so a write under
-- session_replication_role = replica keeps the table too; only `alter table issues disable
-- trigger` turns them off. Every name in the bodies is written with its schema, since a trigger
-- runs under the caller's search_path.
--
-- What it locks. Each create trigger and enable always trigger takes SHARE ROW EXCLUSIVE on
-- issues and holds it to the commit: a read of issues waits for nothing, and a write of an issue
-- waits for the migration to commit, under a 500 ms lock_timeout, so the migration gives up
-- before it holds back writers behind an open write and the runner applies it again. The fill
-- then folds every issue in the same transaction, under that lock, so no write lands between
-- the triggers and the fill; writers of issues wait for that one statement. An earlier release
-- serving beside this build neither reads nor writes the table, and the triggers keep it for that
-- release's writes too.
set local lock_timeout = '500ms';

create table public.issue_folds (
  key text primary key,
  project_key text not null,
  key_folded text not null,
  title_folded text not null
);

create function public.issue_fold(t text) returns text
  language sql immutable parallel safe
  return case
    when pg_catalog.octet_length(t) = pg_catalog.char_length(t)
      then pg_catalog.lower(t collate pg_catalog."C") collate pg_catalog."default"
    else pg_catalog.lower(t collate pg_catalog."und-x-icu") collate pg_catalog."default"
  end;

create function public.issue_folds_write() returns trigger
  language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    delete from public.issue_folds where key = old.key;
    return null;
  end if;
  if tg_op = 'UPDATE' and old.key <> new.key then
    delete from public.issue_folds where key = old.key;
  end if;
  insert into public.issue_folds (key, project_key, key_folded, title_folded)
  values (new.key, new.project_key, public.issue_fold(new.key), public.issue_fold(new.title))
  on conflict (key) do update
    set project_key = excluded.project_key, key_folded = excluded.key_folded, title_folded = excluded.title_folded;
  return null;
end
$$;

create function public.issue_folds_truncate() returns trigger
  language plpgsql as $$
begin
  truncate public.issue_folds;
  return null;
end
$$;

create trigger issue_folds_insert after insert on public.issues
  for each row execute function public.issue_folds_write();
create trigger issue_folds_update after update of key, title, project_key on public.issues
  for each row
  when (old.key is distinct from new.key or old.title is distinct from new.title or old.project_key is distinct from new.project_key)
  execute function public.issue_folds_write();
create trigger issue_folds_delete after delete on public.issues
  for each row execute function public.issue_folds_write();
create trigger issue_folds_truncate after truncate on public.issues
  for each statement execute function public.issue_folds_truncate();
alter table public.issues enable always trigger issue_folds_insert;
alter table public.issues enable always trigger issue_folds_update;
alter table public.issues enable always trigger issue_folds_delete;
alter table public.issues enable always trigger issue_folds_truncate;

insert into public.issue_folds (key, project_key, key_folded, title_folded)
select key, project_key, public.issue_fold(key), public.issue_fold(title)
from public.issues;
