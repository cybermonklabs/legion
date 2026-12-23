-- replaces: 20261116163813_issue_role_holders.up.sql sha256:49852b66838764e7d3005ae179f5ff5b485c36056ae36f70b178c6de6d53ddfb
--
-- 20261116163813_issue_role_holders.up.sql — the session that holds each Legion role of an issue.
--
-- The Legion daemon gives each of its sessions one role of one issue, and it is the only party
-- that does. It publishes the live set of each issue when a claim readies, when a claim ends and
-- at each boot. Until 20261203183106_issue_role_holders_by_session the route stored that set here
-- (PUT /api/v1/issues/{key}/role-holders, api/issue_role_holders.go). Since then
-- issue_role_session_holders holds it by session, and each publication keeps here a copy folded
-- to one session per role, which servers of earlier releases read while a release rolls out. The
-- release of 20261128161114_check_results_no_role began to read this table in the write
-- transaction of a result, so that the stored role of a result is the role that its session holds
-- and not a role that its caller named. Since 20261203183106 the results route reads
-- issue_role_session_holders instead (api/results.go, through readIssueActorRole), so the body's
-- comment "The results route of a later release reads the role of one session on one issue" above
-- the unique index describes the route before that change.
--
-- The key is (issue_key, role): the table holds one session per role of an issue. When this was
-- written the daemon kept one claim per issue and role; since 20261203183106 two sessions can hold
-- one role, and the route writes here the session its fold keeps. The unique index on (issue_key,
-- session) keeps a session to one role of an issue, so a read by session finds at most one row.
-- The daemon publishes the whole set of an issue at once, and the route replaces the rows of the
-- issue with it, so a session whose claim ended leaves the set and no delete route is necessary.
-- The issue cascades, since the row has nothing to say once its issue is gone. This migration's
-- check held role to the six Legion roles (legionclaim.Roles), so a misspelt role was refused
-- where it was written; 20261124122030_issue_role_holders_any_role replaced it with a check of the
-- role grammar other than `controller`, the names the route takes (legionclaim.IsRole).
--
-- The row is the daemon's own fact, not a person's. Of the server's routes, only the daemon's
-- publication writes here; going/eval's WriteSeed also writes the holders of the seed it loads into
-- a migrated database. In the release that added this table a write appended no issue event.
-- Since a later release, each publication that changes the fold appends
-- issue.role_holders_changed (api/issue_role_holders.go says why), so the issue's event log, not
-- this table, says which session held each role at a past time.
--
-- A new table that no earlier release names: nothing existing is read or rewritten, and the
-- release before this one neither reads nor writes it, so it rolls
-- (`internal/dispatch/store/README.md`). The
-- foreign key holds issues in SHARE ROW EXCLUSIVE for the short transaction of the migration, so
-- an issue write waits behind it while a read does not. The identifier is the UTC moment this was
-- written, as `migrationid` requires of every migration past the numbered series
-- (`internal/dispatch/store/README.md`).
-- replaces: 20261116163813_issue_role_holders.up.sql sha256:0e9ada0dfb72410160dcac91053f32321d921ca856c00dd6dbde63801f82fac9
-- replaces: 20261116163813_issue_role_holders.up.sql sha256:74accffd74db82d1cf050d8577b673d74e41da357373d9553368a444bf3cf36e
-- replaces: 20261116163813_issue_role_holders.up.sql sha256:772e21332cb2c41c13470da4f05d7656b8afcbb4ea0a48293a5685608154c832
--
-- `POST /api/v1/issues/{key}/results` stores the recording session's role on the recording issue,
-- or no role when the session holds none or lacks proof in a project that requires it. The
-- release that added the table still stored the role named in the request.
create table issue_role_holders (
  issue_key text not null references issues(key) on delete cascade,
  role text not null check (role in ('architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger')),
  session text not null check (btrim(session) <> ''),
  recorded_at timestamptz not null default now(),
  primary key (issue_key, role)
);

-- The results route of a later release reads the role of one session on one issue. The primary
-- key answers nothing about session, and the index also keeps a session to one role of an issue.
-- The table is new and empty, so the index is built with it.
create unique index issue_role_holders_issue_session on issue_role_holders (issue_key, session);
