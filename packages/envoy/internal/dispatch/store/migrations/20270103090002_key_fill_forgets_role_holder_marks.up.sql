-- 20270103090002_key_fill_forgets_role_holder_marks.up.sql
--
-- 20270101142003 dropped project_role_holder_marks. No server of the release before walks it, so none adds the row again.
--
-- No .down.sql: no release at or above the rollback floor walks the table.
delete from public.key_fills where table_name = 'project_role_holder_marks';
