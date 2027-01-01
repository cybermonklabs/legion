-- 20270101174530_merge_bot_staging_cancel_check_wait.down.sql
--
-- The rollback an operator runs by hand: the column, and with it the read role's grant of it. The
-- journal then keeps no wait for a push's lost work. Run it only against a build that does not
-- read the column. It also takes the migration's version off schema_migrations, so the next boot
-- of a build that carries the migration adds the column and its grant again.
set local lock_timeout = '500ms';
alter table public.merge_bot_staging_pushes drop column cancel_check_wait;
delete from public.schema_migrations where version = 20270101174530;
