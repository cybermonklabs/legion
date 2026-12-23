-- replaces: 20261203183106_issue_role_holders_by_session.up.sql sha256:2d108b540f3c78ba8cfcb9e91c0c2f15278c1c51edaa952a21d92f9062b0aff7
-- 20261203183106_issue_role_holders_by_session.up.sql — each session that holds a role of an issue,
-- two sessions of one role among them, with the claim it holds the role by, beside the
-- one-row-per-role issue_role_holders the release before reads and writes.
--
-- issue_role_holders is keyed by (issue_key, role), one claim per issue and role. Two claims of one
-- issue hold one role: the agent of a key works a step of another role than its name, beside that
-- role's own claim of an earlier version of the plan. The daemon publishes the session of each live
-- claim, so the set of such an issue names a role twice, which a table keyed by (issue_key, role)
-- cannot hold.
--
-- This is the expanding half of an expand-then-contract change (internal/dispatch/store/README.md),
-- so it drops, renames and narrows nothing. issue_role_holders keeps its primary key (issue_key,
-- role), its unique index on (issue_key, session) and its columns, exactly as the release before
-- has them, and that release reads and writes it unchanged.
--
-- The new table issue_role_session_holders is keyed by (issue_key, session), so a role can have
-- several sessions, and a session still holds one role of an issue. For each session it holds the
-- role it holds, the claim it holds the role by (claim), whether that claim works the role's step
-- (works_step) as the daemon's record gives it, and when the pair was recorded. It is filled from
-- issue_role_holders, one row per stored pair, with no claim (the empty string), works_step false
-- and the stored recorded_at: a row the release before wrote names neither claim nor works_step.
--
-- A server of this release writes both tables (api/issue_role_holders.go, putIssueRoleHoldersFrom):
-- one statement deletes the issue's rows of issue_role_session_holders and of issue_role_holders,
-- and, where the body names a holder, a second inserts the new by-session set together with one
-- issue_role_holders row per role — the holder whose claim works the role's step, else the newest
-- (recorded_at, then session), the fold it keeps. A server of the release before writes
-- issue_role_holders alone, with its PUT's `on conflict (issue_key, role)` insert, which the kept
-- primary key still takes, so while both builds serve during this release's roll that server
-- answers 200 and loses nothing. Its write reaches issue_role_session_holders through the trigger
-- below.
--
-- role_holders_mirror fires after every insert, update and delete on issue_role_holders and mirrors
-- the row into issue_role_session_holders: an insert or update upserts the (issue_key, session) row
-- with the pair's role and recorded_at and no claim, and a delete removes it, so the release
-- before's whole-set replace (its delete of the omitted pairs then its insert of the rest) mirrors
-- each row of issue_role_holders. The trigger mirrors only rows of issue_role_holders, so during a
-- roll that mixes this release's by-session publications with the release before's writes, a session
-- that exists only in issue_role_session_holders survives a release-before replace, and a row it keeps
-- without changing daemon_proven keeps its claim and works_step: the new table can hold a session the
-- old table does not. A write of this release sets legion.role_holders_by_session to 'on' for
-- its transaction (set local), which the trigger reads (current_setting(..., true)) and skips, so
-- this release's own writes of issue_role_holders do not fire it over a set it has already written
-- to issue_role_session_holders; a write of the release before sets nothing, so the trigger fires.
-- The form follows the existing Dispatch triggers (0057_issues_search_trigger.up.sql and the later
-- ones).
--
-- The new table holds no row at this schema and the migration fills it from issue_role_holders,
-- which it only reads, and the function and the trigger are catalogue writes: nothing existing is
-- refused or rewritten. The migration takes SHARE ROW EXCLUSIVE on issue_role_holders first, then
-- the create holds issues in SHARE ROW EXCLUSIVE through its foreign key. A role-holder write
-- (api/issue_role_holders.go, putIssueRoleHoldersFrom) reads issues before it writes
-- issue_role_holders, but neither that read's ACCESS SHARE nor its foreign-key check's ROW SHARE
-- on issues conflicts with SHARE ROW EXCLUSIVE. Of its locks that do, it takes issue_role_holders'
-- ROW EXCLUSIVE first and issues' ROW EXCLUSIVE (its event's append) after, the migration's order,
-- so the roll and an old server's write cannot deadlock. The
-- fill reads one row of issue_role_holders for each role a daemon published. The identifier is the
-- UTC moment this file was created, as every migration past the numbered series is named.
-- replaces: 20261203183106_issue_role_holders_by_session.up.sql sha256:920ee6b55481804c2ea1d6951cc3814f20826c931d57b3452804d29a82d1cec0
-- replaces: 20261203183106_issue_role_holders_by_session.up.sql sha256:0314a183e0c4439ef5dc0178c5d5fca227c6c84dcfb19c072fff3897e7d793a4
-- replaces: 20261203183106_issue_role_holders_by_session.up.sql sha256:a3d240df37364a513b21ee77bdacb87ed8dada648f506c7598b01801e19f9fc1
--
-- `GET /api/v1/issues/{key}/role-holders`, `GET /api/v2/issues/{key}/role-holder-set` and the
-- previous fold a publication's event names read issue_role_session_holders and fold it to one
-- session per role (api/issue_role_holders.go, readIssueRoleHolders). The release that moved those
-- reads added no migration. Since then, 20261222141800_role_holder_session_proof has added
-- issue_role_session_holders.daemon_proven and replaced the body of role_holders_mirror(), which
-- also sets daemon_proven false on a row it updates. The dual write, the transaction marker, the
-- trigger, issue_role_holders and its primary key stay as this file left them, and servers of
-- earlier releases still read issue_role_holders while a release rolls out. The contract half
-- ends the dual write and the trigger and drops issue_role_holders' own key, no earlier than every
-- running Dispatch server runs a release that reads nothing from issue_role_holders and every
-- daemon that publishes role holders runs this release or a later one.
--
-- It serves the by-session set, with each holder's claim and `works_step`, at `PUT` and `GET
-- /api/v2/issues/{key}/role-holder-session-set`, a new route the previous release does not serve;
-- `/api/v1/issues/{key}/role-holders` and `/api/v2/issues/{key}/role-holder-set`, which the
-- previous release serves too, keep their one-session-per-role shape and answer the fold (see the
-- [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) and
-- the [HTTP API reference](https://cybermonklabs.github.io/legion/dispatch/reference/api/)).
-- There is no deploy order: a publication of a role two sessions hold to
-- `/api/v2/issues/{key}/role-holder-session-set` that a server of the previous release does not
-- serve is answered with its router's `404 NO_ROUTE`, which a publisher must read as a wait, so
-- Dispatch and its callers deploy in either order.
-- The `role-holder-set` and `/api/v1` routes, which the previous release serves with its own
-- handler, keep their one-session-per-role shape; a claim member sent to them is dropped in
-- silence (the decode ignores a field the shape does not declare), and two sessions of one role
-- are refused a coded `400`.
-- There is no down file. The way back is the one transaction that closes this header, run against
-- Dispatch's database with every server of this release or a later one stopped,
-- through psql '<DATABASE_URL>' -X -v ON_ERROR_STOP=1, and before the way back of any earlier
-- migration. It drops the trigger, its function and the new table, and deletes this migration's
-- version row, so the roll forward runs this file again. Where
-- 20261222141800_role_holder_session_proof is recorded, add `delete from schema_migrations where
-- version = 20261222141800;` to that transaction: the drop of the table drops the daemon_proven
-- column that migration added, and only a run of that migration adds it again. It costs nothing
-- the release before holds: issue_role_holders is untouched, so the sessions it names and their
-- roles stand.
--
-- begin;
-- drop trigger role_holders_mirror on issue_role_holders;
-- drop function role_holders_mirror();
-- drop table issue_role_session_holders;
-- delete from schema_migrations where version = 20261203183106;
-- commit;

lock table issue_role_holders in share row exclusive mode;

create table issue_role_session_holders (
  issue_key text not null references issues(key) on delete cascade,
  role text not null check (role ~ '^[a-z][a-z0-9-]{0,31}$' and role <> 'controller'),
  session text not null check (btrim(session) <> ''),
  claim text not null default '',
  works_step boolean not null default false,
  recorded_at timestamptz not null default now(),
  primary key (issue_key, session)
);

insert into issue_role_session_holders (issue_key, role, session, recorded_at)
select issue_key, role, session, recorded_at from issue_role_holders;

create function role_holders_mirror() returns trigger language plpgsql as $$
begin
  if current_setting('legion.role_holders_by_session', true) is distinct from 'on' then
    if tg_op = 'DELETE' then
      delete from issue_role_session_holders
        where issue_key = old.issue_key and session = old.session;
      return old;
    end if;
    insert into issue_role_session_holders (issue_key, role, session, recorded_at)
      values (new.issue_key, new.role, new.session, new.recorded_at)
      on conflict (issue_key, session) do update
        set role = excluded.role, recorded_at = excluded.recorded_at,
            claim = '', works_step = false;
  end if;
  if tg_op = 'DELETE' then
    return old;
  end if;
  return new;
end $$;
create trigger role_holders_mirror after insert or update or delete on issue_role_holders
  for each row execute function role_holders_mirror();
