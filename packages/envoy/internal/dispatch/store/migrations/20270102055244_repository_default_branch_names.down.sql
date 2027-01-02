-- 20270102055244_repository_default_branch_names.down.sql
--
-- The rollback an operator runs by hand on a lasting image rollback, with no process of the release
-- that carries 20270102055244 serving: it drops repository_fact_clears and the five columns the up
-- file added, which no earlier build reads or writes. It deletes the migration's version row last,
-- so the next boot of a release that carries it applies it again.
drop table public.repository_fact_clears;

alter table public.repository_default_branches
    drop column fork,
    drop column full_name,
    drop column named_at,
    drop column repository_id,
    drop column observed_from;

delete from schema_migrations where version = 20270102055244;
