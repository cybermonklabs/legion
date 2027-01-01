-- 20261202231036_issue_role_holder_revisions.up.sql — the revision of each issue's role-holder
-- set, and the triggers on issue_role_holders that keep it.
--
-- The read and the PUT of an issue's role-holder set answer the set's revision, and a PUT may name
-- expected_revision, the revision of the set it replaces: a stored set at another revision answers
-- 409 ROLE_HOLDERS_CHANGED and changes nothing (api/issue_role_holders.go). The revision is 0 for a
-- set that no write changed. It rises by one with each role-holder write of this build that changes
-- a pair of the per-role fold of the set, and with each other transaction that inserts, deletes or
-- changes a pair of issue_role_holders, from any build: a write that deletes and inserts every pair
-- of the set it publishes, as the release before this one's /api/v1 route does, raises it also
-- where the pairs end as they were.
--
-- issue_role_holder_revisions is one row for each issue whose set a transaction changed since this
-- migration: the revision, and xid, the transaction that last raised it. No row is revision 0, so
-- there is no backfill: a set stored before the migration reads 0 until a write changes it. A
-- cleared set keeps its row, and the row goes with its issue (on delete cascade).
--
-- The triggers keep the table for every write of issue_role_holders but this build's role-holder
-- write, so a write of a build before this one, which knows no revision, raises it while both
-- builds serve. This build's write sets legion.role_holder_revision for its transaction (set
-- local), which no earlier build sets: issue_role_holders_revise reads it first and then raises
-- nothing, and the write raises the revision itself, once, where the per-role fold changes a pair
-- (api/issue_role_holders.go). So its repair of a copy in issue_role_holders that a roll left
-- behind the by-session set (migration 20261203183106_issue_role_holders_by_session) leaves the
-- revision. The setting is not legion.role_holders_by_session, which the builds since that
-- migration set too. Migration 20261222211500_issue_role_session_holder_revisions runs the same
-- function from the same triggers on issue_role_session_holders, the table the routes fold the set
-- from. issue_role_holders_revise runs after each row that a statement inserts or
-- deletes, and after each update whose old and new pair differ in role or session: Postgres fires
-- an `update of role, session` trigger for `set session = session` too, so the when clause is what
-- keeps an update that leaves each pair as it was from raising it. An update of daemon_proven
-- alone names neither column and fires nothing. A row-level trigger fires for each row a
-- statement changed and for no row an `insert ... on conflict do nothing` skipped.
--
-- One transaction raises the revision once, however many rows and statements it changes: the
-- function writes revision + 1 only where the row's xid is not the current transaction's
-- (pg_current_xact_id(), the top-level transaction's id with its epoch, which never wraps), and
-- the first change of an issue with no row inserts revision 1. So one publication's delete and
-- insert are one step. The function reads the issue's row of issues before it writes, and writes
-- nothing for an issue whose row is gone: a cascade from an issue's delete neither fails on the
-- foreign key nor makes the row again, and the table's own cascade takes the row.
--
-- Every table in the function is written with its schema, and every function it calls with
-- pg_catalog: it runs under the caller's search_path, and a login that can create objects in schema
-- public must not be able to put a table or function of its own ahead of these. Its one type name
-- (text) and its operators are not qualified.
--
-- The release before this one never reads the table and writes issue_role_holders as before, so
-- the two run against this schema at once (docs/site/src/content/docs/dispatch/server/processes.md,
-- "Two builds at once").
--
-- Locks: the migration takes issue_role_holders SHARE ROW EXCLUSIVE first, then the new table's
-- foreign key takes issues SHARE ROW EXCLUSIVE, and each CREATE TRIGGER keeps issue_role_holders,
-- until the commit, so a write of either waits for the migration's short transaction while a read
-- does not. That is the order a role-holder write of a serving build takes them (its delete and
-- insert, then its event's update of issues), so the two cannot deadlock. Nothing existing is read
-- or rewritten. Each wait runs under a 500 ms lock_timeout: while a lock request waits for a writer
-- already in flight, every later writer of its table queues behind it, and each event of an issue
-- writes the issue's row of issues. The bound keeps that queue to half a second; then the runner
-- rolls the attempt back, which gives up issue_role_holders too, and applies the migration again.
set local lock_timeout = '500ms';

lock table public.issue_role_holders in share row exclusive mode;

create table public.issue_role_holder_revisions (
  issue_key text primary key references public.issues(key) on delete cascade,
  revision bigint not null check (revision >= 1),
  xid xid8 not null
);

create function public.issue_role_holders_revise() returns trigger language plpgsql as $$
declare
  changed_issue text;
begin
  if pg_catalog.current_setting('legion.role_holder_revision', true) = 'on' then
    return null;
  end if;
  if tg_op = 'DELETE' then
    changed_issue := old.issue_key;
  else
    changed_issue := new.issue_key;
  end if;
  insert into public.issue_role_holder_revisions as r (issue_key, revision, xid)
  select i.key, 1, pg_catalog.pg_current_xact_id() from public.issues i where i.key = changed_issue
  on conflict (issue_key) do update set revision = r.revision + 1, xid = excluded.xid
  where r.xid <> excluded.xid;
  return null;
end $$;

create trigger issue_role_holders_revise_insert after insert on public.issue_role_holders
  for each row execute function public.issue_role_holders_revise();
create trigger issue_role_holders_revise_delete after delete on public.issue_role_holders
  for each row execute function public.issue_role_holders_revise();
create trigger issue_role_holders_revise_update after update of role, session on public.issue_role_holders
  for each row when (old.role is distinct from new.role or old.session is distinct from new.session)
  execute function public.issue_role_holders_revise();
