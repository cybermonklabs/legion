-- Keep the reason an architect could not yet read a merge's outcome. Reconcile
-- every unread receipt before rolling back to a build that cannot read it.
--
-- begin;
-- do $$
-- begin
--     if exists (select 1 from work_pr_finalized where outcome = 'unread') then
--         raise exception 'reconcile unread pull request finalizations before rolling back';
--     end if;
-- end
-- $$;
-- drop index if exists work_pr_finalized_unread;
-- alter table work_pr_finalized drop column if exists unread_reason;
-- delete from schema_migrations where version = 20261224004252;
-- commit;

ALTER TABLE work_pr_finalized ADD COLUMN unread_reason text;

CREATE INDEX work_pr_finalized_unread ON work_pr_finalized (repo, number)
    WHERE outcome = 'unread';
