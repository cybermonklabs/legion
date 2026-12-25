-- The rollback an operator runs by hand, with no process of this release serving; run it only
-- while this migration is the newest one applied.
drop table delivery_check_catchup_gaps;
drop table delivery_check_catchups;
drop function delivery_check_catchups_scope();
