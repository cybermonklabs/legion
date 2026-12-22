-- Stop builds that read task_reservations before running this script. It discards the task claims.
-- Run with psql -v ON_ERROR_STOP=1 --single-transaction -f <file>.
set local lock_timeout = '5s';
drop table task_reservations;
drop table task_reservation_operations;
delete from schema_migrations where version = 20261222041003;
