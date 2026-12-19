-- The rollback an operator runs by hand after 20261217042208's and 20261217042207's: it drops the
-- function their triggers run. While either trigger stands, Postgres refuses the drop because the
-- trigger depends on the function, and the refusal rolls back the whole script, which runs as one
-- transaction, so it cannot run out of order. task_progress_owed and its rows stay: no earlier
-- build reads them, and a build that carries these migrations counts every row left there at its
-- next boot. It also takes the migration's version off schema_migrations, so the next boot of any
-- build that carries the migration creates the function again through the migration runner, before
-- the triggers that run it.
--
-- It takes two more versions off schema_migrations, so that boot also runs them again:
--   - the seed's (20261217042209), which owes every issue whose count no stamp of this release's
--     rule vouches for: while the function was gone no write was owed, and a build older than
--     20261209152803 writes counts with no stamp, so the seed owes whatever drift such a write left;
--   - 20261217042205's, whose index on issue_task_progress_rules goes with the table when
--     20261209152803's rollback drops it, while 20261217042205's version row stays. Its statement is
--     create index concurrently if not exists, so the boot builds the index only where it is gone.
--
-- The function reads issue_task_progress_rules, which 20261209152803's rollback drops, and Postgres
-- tracks no dependency of a PL/pgSQL body on the tables it reads. Rollbacks run in reverse version
-- order (internal/dispatch/store/README.md, "Rollbacks run in reverse version order"), so this
-- script, and those of the triggers, run before 20261209152803's, and the table is dropped only
-- once nothing reads it.
begin;
drop function if exists task_progress_owe();
delete from schema_migrations where version in (20261217042205, 20261217042206, 20261217042209);
commit;
