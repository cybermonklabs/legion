-- The rollback an operator runs by hand, once no process of a build that carries this migration
-- serves: no earlier build listens on the channel, so nothing it does depends on this notification.
-- It removes the notification these triggers add to the commit of every registration, deregistration
-- and prune. The drops hold ACCESS EXCLUSIVE on server_processes for their catalog writes alone,
-- which every heartbeat waits behind; under the lock timeout below the script gives up with 55P03,
-- and as it runs as one transaction it can simply be run again. It also takes the migration's
-- version off schema_migrations, so the next boot of any build that carries the migration applies
-- it again through the migration runner, with the runner's own lock timeout and retries: a build
-- whose announcer hears no process leave would otherwise leave the fleet's commit unannounced at
-- the end of a roll.
begin;
set local lock_timeout = '2s';
drop trigger if exists server_processes_left on server_processes;
drop trigger if exists server_processes_joined on server_processes;
drop function if exists server_processes_membership_notify();
delete from schema_migrations where version = 20261222114400;
commit;
