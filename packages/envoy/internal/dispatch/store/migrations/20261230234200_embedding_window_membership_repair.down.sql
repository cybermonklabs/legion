-- Run only after every consumer of membership repair has stopped. An image rollback needs no schema change.
begin;
set local lock_timeout = '500ms';
drop trigger embedding_window_membership_completion_guard on embedding_window_membership_repair;
drop trigger embedding_window_membership_owed_guard on embedding_window_membership_owed;
drop function embedding_window_membership_guard();
drop table embedding_window_membership_owed;
drop table embedding_window_membership_repair;
delete from schema_migrations where version = 20261230234200;
commit;
