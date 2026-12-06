-- 20261206171402_rule_project_switch.up.sql — the switch that turns R1's copied projects on and
-- off (INFRA-7591, migration (0c) of plan section 10; plan P13, section 6 "When" and "Arrivals").
--
-- rule_project_earlier_mark, one row:
--   - seen_at, when an earlier build was last seen arriving: its dashboard publish or its
--     registration, each an insert at rule_project_writer 0, which migration (0d)'s arrival
--     triggers stamp. store.EarlierRuleProjectWriter reads an earlier build while the mark is
--     younger than store.OwnerLockMarkWindow (an hour), which covers an earlier boot from its
--     publish to its registration; this migration stamps it at its own now(), so the fill's first
--     pass waits one such window for an earlier build between its publish and its registration;
--   - generation, the epoch: each arrival and the last graceful deregistration of this build raise
--     it, and a pass of the fill whose generation moved while it ran starts again;
--   - writing, whether this change's triggers act: the fill's full pass sets it at its start, the
--     arrivals and the last deregistration clear it;
--   - arrived_commit, the commit of the newest earlier build that arrived.
-- rule_project_reading, one row: reading, whether the policies and the owner reads read a copy
-- (dispatch_viewer_projects answers null while it is false, so each policy decides each row by
-- #6138's viewer). The fill's end sets it, only where generation did not move; whatever clears
-- writing clears it too. It is a table of its own so that the fill's end, which sets it, changes no
-- row that a writer's for key share read of the mark locks (round 61's finding 2). Every path that
-- writes them takes the gate (store.RuleProjectGateNamespace, store.RuleProjectGateKey), then the
-- mark's row, then the reading row.
--
-- Both literal rows hold writing and reading false, so the release that serves while the migration
-- runs, and this release until its fill's first pass ends, meets no copy: no trigger of this change
-- sets a value or takes a lock, and no policy reads a copy.
--
-- Both tables are the owner's alone: row security and the owner-only policy viewer, which passes
-- every role but the request role, so dispatch_app neither reads nor writes either (class OW,
-- store.RowSecurityClasses). The owner, which bypasses row security that is not forced, reads and
-- writes them. No GRANT or REVOKE (plan P10).
--
-- Locks: each create table makes a new table, and each insert writes the table its file makes and
-- nothing else, so no table of the release before is locked or read. Rollback is an image
-- rollback: the release before names neither table.

create table public.rule_project_earlier_mark (
	singleton boolean primary key default true check (singleton),
	seen_at timestamptz not null,
	generation bigint not null,
	writing boolean not null,
	arrived_commit text
);

alter table public.rule_project_earlier_mark enable row level security;
create policy viewer on public.rule_project_earlier_mark for all to public
	using ((select not dispatch_request_role()))
	with check ((select not dispatch_request_role()));

insert into public.rule_project_earlier_mark (singleton, seen_at, generation, writing) values (true, now(), 0, false);

create table public.rule_project_reading (
	singleton boolean primary key default true check (singleton),
	reading boolean not null
);

alter table public.rule_project_reading enable row level security;
create policy viewer on public.rule_project_reading for all to public
	using ((select not dispatch_request_role()))
	with check ((select not dispatch_request_role()));

insert into public.rule_project_reading (singleton, reading) values (true, false);
