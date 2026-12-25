-- The rollback an operator runs by hand, with no process of this release serving; run it only
-- while this migration is the newest one applied.
set local lock_timeout = '500ms';
drop trigger delivery_check_run_lock_insert on delivery_runs;
drop function delivery_check_run_lock_insert();
drop function delivery_check_run_lock_key(text, bigint);
drop table delivery_check_catchup_gaps;
drop table delivery_check_catchups;
drop function delivery_check_catchups_scope();
