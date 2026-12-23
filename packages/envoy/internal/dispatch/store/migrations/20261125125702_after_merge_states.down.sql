-- 20261125125702_after_merge_states.down.sql
--
-- The rollback an operator runs by hand, with no process of the release that carries
-- 20261125125702 serving: the release before it reads none of what this drops. It loses every
-- stored hold, deploy, merge commit, merge time, run attempt and check mark. It deletes the
-- migration's version row last, so a release that carries it applies it again at its next boot
-- with DISPATCH_MIGRATE_STEP off, or its next `envoy-dispatch migrate` with it on. It is one
-- statement, so all drops and the delete are one transaction however it is run: run by psql with
-- autocommit, a failure of the delete leaves every index, table and column and the version row as
-- they were.
--
-- It refuses, changing nothing, while schema_migrations records 20261203074731, 20261203074732 or
-- 20261203080541. Each builds on deploys, and each .up.sql prints its own rollback, which runs
-- first, newest first. Under 20261203080541, drop table deploys fails on pull_request_deploys'
-- foreign key; under the other two it would drop the columns and indexes they add to deploys and
-- leave their versions recorded, so no boot would put those back.
--
-- It sets lock_timeout to 5 s for its transaction. It locks check_results, deploys, commit_holds,
-- pull_request_heads and delivery_runs in that order and holds each to its end, so a wait for a
-- later one would otherwise hold the earlier ones while every read of them queued behind it; a
-- wait past 5 s fails it, changing nothing, and it runs again once the holder ends.
do $$
declare
	later text;
begin
	perform set_config('lock_timeout', '5s', true);
	select string_agg(version::text, ', ' order by version desc) into later
	from schema_migrations
	where version in (20261203074731, 20261203074732, 20261203080541);
	if later is not null then
		raise exception 'schema_migrations records %, which build on deploys: run the rollback each one''s .up.sql prints first, newest first, each with psql -v ON_ERROR_STOP=1 --single-transaction', later;
	end if;
	drop index check_results_live;
	alter table check_results drop column check_program, drop column check_subject;
	drop table deploys;
	drop table commit_holds;
	drop index pull_request_heads_merged_head_ref;
	alter table pull_request_heads drop column merged_at, drop column merge_commit_sha;
	alter table delivery_runs drop column run_attempt;
	delete from schema_migrations where version = 20261125125702;
end $$;
