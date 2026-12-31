-- 20261231205600_check_results_controller_role.up.sql
--
-- check_results_role_check refuses the role controller since 20261202192055, and is not valid, so a result that was stored
-- before kept that role. PostgreSQL applies the check to each later write of the row, whichever column it changes. So no
-- write of such a row went through any more, and the key fill stopped there. The empty role says that a result was
-- recorded in no role; the event of the result keeps the word that was given.
--
-- This reads the table once and locks the rows that it changes, one in production. The triggers on an update give the row
-- its keys. None of them owes a notice or changes a list.
--
-- The release before reads an empty role too, so a rollback is an image rollback.
set local lock_timeout = '3s';

update public.check_results set role = '' where role = 'controller';
