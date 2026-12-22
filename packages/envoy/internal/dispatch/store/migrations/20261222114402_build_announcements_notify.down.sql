-- The rollback an operator runs by hand, once no process of a build that carries this migration
-- serves: every earlier build's announcer reads the announcements on its own timer and listens on
-- no channel, so nothing it does depends on this notification. It removes the notification this
-- trigger adds to the commit of every announcement insert. The drop holds ACCESS EXCLUSIVE on
-- server_build_announcements for its catalog write alone; under the lock timeout below it gives up
-- with 55P03, and the whole script, which runs as one transaction, can simply be run again. It also
-- takes the migration's version off schema_migrations, so the next boot of any build that carries
-- the migration applies it again through the migration runner, with the runner's own lock timeout
-- and retries: a build whose announcer finds no notification would otherwise leave the fleet's
-- commit unannounced at the end of a roll.
begin;
set local lock_timeout = '2s';
drop trigger if exists server_build_announcements_notify on server_build_announcements;
drop function if exists server_build_announcements_notify();
delete from schema_migrations where version = 20261222114402;
commit;
