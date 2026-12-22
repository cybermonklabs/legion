-- An image rollback needs no schema change. Run this only after stopping every
-- build that uses the status binding. It discards status authority and its last
-- intent without changing the P0 grant or the daemon's publication revision.
-- After an image rollback and roll-forward, clear the controller as a person or
-- restart the broker-enabled daemons before listing a project: the older image
-- never updates status_session, and a republish at the same revision is ignored.
-- Run with psql -v ON_ERROR_STOP=1 --single-transaction -f <file>.
set local lock_timeout = '5s';
alter table project_controllers
  drop column status_session,
  drop column published_status_session;
delete from schema_migrations where version = 20261221234500;
