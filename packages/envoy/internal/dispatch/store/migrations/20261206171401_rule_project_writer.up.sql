-- 20261206171401_rule_project_writer.up.sql — which build wrote a registration or a dashboard
-- publish: one that keeps R1's copied projects or one before it (INFRA-7591, migration (0b) of
-- plan section 10).
--
-- R1's copies act only while no build without this change serves (plan P13, section 6 "When"):
-- each lock order of this change differs from the base's, so while an earlier build serves nothing
-- of this change takes a lock or sets a value, and no policy reads a copy. A build of this change
-- writes processes.RuleProjectWriter (1) into rule_project_writer: its registration
-- (processes.admit) and its dashboard publish (dashboard.Publish). A release before names no such
-- column, so its rows read the default 0. store.EarlierRuleProjectWriter reads the registry for a
-- live row at 0, and the triggers of migration (0d) fire for an insert at 0, which an earlier
-- build's boot makes first by its publish, then by its registration.
--
-- Each column has a constant default and no constraint, so ALTER TABLE adds it in the catalog alone
-- and rewrites no row (pgmigrate's catalog-only kinds), whatever either table's size. The release
-- before names its columns in every insert and select on both tables, so it neither reads nor
-- writes the column. Rollback is an image rollback: the columns stay, and the release before's rows
-- read 0, as they should.
--
-- Locks: each ALTER takes its table ACCESS EXCLUSIVE until commit. A dashboard retirement read
-- takes dashboard_builds before server_processes (api/dashboard_builds.go), opposite to these
-- ALTERs. Bound the lock upgrade below the default deadlock_timeout (1 s), as 20261109022248 does:
-- 55P03 retries the whole migration before either side can lose a cycle with 40P01. The runner's
-- first locks retain their separate 2 s bound.
set local lock_timeout = '500ms';

alter table public.server_processes
	add column rule_project_writer integer not null default 0;

alter table public.dashboard_builds
	add column rule_project_writer integer not null default 0;
