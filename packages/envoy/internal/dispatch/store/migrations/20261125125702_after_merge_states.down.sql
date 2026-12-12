-- 20261125125702_after_merge_states.down.sql
--
-- The rollback an operator runs by hand, with no process of the release that carries
-- 20261125125702 serving: the release before it reads none of what this drops. It loses every
-- stored hold, deploy, merge commit, merge time and check mark. It deletes the migration's version
-- row last, so the next boot of a release that carries it applies it again. It is one statement,
-- so all drops and the delete are one transaction however it is run: run by psql with autocommit,
-- a failure of the delete leaves every index, table and column and the version row as they were.
do $$
begin
	drop index check_results_live;
	alter table check_results drop column check_program, drop column check_subject;
	drop table deploys;
	drop table commit_holds;
	drop index pull_request_heads_merged_head_ref;
	alter table pull_request_heads drop column merged_at, drop column merge_commit_sha;
	alter table delivery_runs drop column run_attempt;
	delete from schema_migrations where version = 20261125125702;
end $$;
