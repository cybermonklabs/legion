-- replaces: 20261120204136_spec_writer_guard.up.sql sha256:995d0fc6f06a5bb6b201597f2877256446397f92c176702c44702e134b18c89b
--
-- 20261120204136_spec_writer_guard.up.sql — the project setting and mark used by the former
-- spec and Verification writer check.
--
-- Before the release that stopped judging a Legion issue's writer by its role and its scope, that
-- check refused a version of an issue's spec or Verification document unless its writer was a
-- person, the issue's architect or an architect above it. This migration stores the two project
-- facts it read:
-- the proven-sessions setting and whether the project had published role holders.
--
-- projects.proven_sessions is the project's setting, off by default. The former spec-writer check
-- required an architect to prove its session while the setting was on. The setting still governs
-- role-holder publications, the role recorded with a result, the status rule for a child and the
-- P0 check of a new child. api/project_proven_sessions.go describes those checks, and
-- api/issue_role_holders.go holds the publication's refusal (writeRoleHoldersNotProven) and the
-- proof test the other three read (roleHolderEligibleSQL, readIssueActorRole).
-- PUT /api/v1/projects/{key}/proven-sessions turns it on, and DELETE on the same path turns it
-- off. Each needs the settings scope, or a credential that proves the session of the project's
-- registered Legion controller (api/controller_rule.go).
-- The release before this migration inserts a project naming its own columns alone, and that row
-- reads as off (internal/dispatch/store/README.md).
--
-- project_role_holder_marks held one row for each project whose role holders Dispatch had taken
-- a publication of (PUT /api/v1/issues/{key}/role-holders). The former writer check applied only to
-- issues of a marked project. In those releases the row was written in the publication's
-- transaction, and nothing deleted it. It is a table of its own and not a column of projects:
-- a write of a projects row from the role-holder route would
-- take that row's lock under the issue's owner lock, while an issue create takes the project's
-- owner lock and then waits for that row to number the issue, the order that deadlocked
-- (api/project_gated_steps.go). In those releases the publication's insert of a mark met no lock
-- an issue create takes: its foreign key took FOR KEY SHARE on the project's row, which the update
-- of a column that is no key does not conflict with. This migration's fill is not such an insert:
-- it runs while the ALTER holds projects' ACCESS EXCLUSIVE lock (below), which an issue create
-- waits for. No project is deleted, so the key does not cascade.
--
-- The fill marks each project that already has a role holder, as its next publication in those
-- releases would.
--
-- Adding a column with a constant default writes the catalog alone and rewrites no row, and the
-- new table holds no row before the fill, which only reads issue_role_holders and issues: nothing
-- existing is refused or rewritten. The column holds projects' ACCESS
-- EXCLUSIVE lock and the foreign key its SHARE ROW EXCLUSIVE lock until the migration commits, the
-- fill included, which reads one row of issue_role_holders for each role a daemon published. The
-- identifier is the UTC moment this file was created, as every migration past the numbered series
-- is named.
-- replaces: 20261120204136_spec_writer_guard.up.sql sha256:35ca6e6be199f55859515c8bc980872c604c5c4df5ba9d96d7dab14a07f9ae80
-- replaces: 20261120204136_spec_writer_guard.up.sql sha256:7f95d62ce12d87afa1f473ce2793b836f62d32ae58b924d8aa1b5011ddc4473d
-- replaces: 20261120204136_spec_writer_guard.up.sql sha256:c716cb07d0cf1d1e5709c7c9ec5513298a00c08974099e13439e73124a7fde71
-- replaces: 20261120204136_spec_writer_guard.up.sql sha256:5a0956a6c129c78ef15636b591cfd30ee786dfbd11b49467e9454b7c72599952
--
-- `projects.proven_sessions` is `boolean not null default false`. In those releases the guard
-- refused a document write with `403 DOCUMENT_WRITER_NOT_ARCHITECT`; a later release removed that
-- guard from every route. `PATCH /api/v2/projects/{key}` also writes the setting.
-- The previous release neither reads nor writes the setting or the mark. From a later release on,
-- no route wrote or read project_role_holder_marks, which stayed in the schema for a later release
-- to drop.
alter table projects add column proven_sessions boolean not null default false;

create table project_role_holder_marks (
  project_key text primary key references projects(key),
  marked_at timestamptz not null default now()
);

insert into project_role_holder_marks (project_key)
select distinct i.project_key
from issue_role_holders h
join issues i on i.key = h.issue_key
on conflict do nothing;
