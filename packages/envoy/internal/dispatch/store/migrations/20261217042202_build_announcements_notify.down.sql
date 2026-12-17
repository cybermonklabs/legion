-- The rollback an operator runs by hand, once no process of a build that carries this migration
-- serves: every earlier build's announcer reads the announcements on its own timer and listens on
-- no channel, so nothing it does depends on this notification. It removes the notification this
-- trigger adds to the commit of every announcement insert. The drop holds ACCESS EXCLUSIVE on
-- server_build_announcements for its catalog write alone; under the lock timeout below it gives up
-- with 55P03 and can simply be run again. It leaves the migration's version row; before a build that
-- carries it serves once more, run its .up.sql statements by hand.
set lock_timeout = '2s';
drop trigger if exists server_build_announcements_notify on server_build_announcements;
drop function if exists server_build_announcements_notify();
