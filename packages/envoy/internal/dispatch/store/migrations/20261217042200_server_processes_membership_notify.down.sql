-- The rollback an operator runs by hand, once no process of a build that carries this migration
-- serves: no earlier build listens on the channel, so nothing it does depends on this notification.
-- It removes the notification these triggers add to the commit of every registration, deregistration
-- and prune. The drops hold ACCESS EXCLUSIVE on server_processes for their catalog writes alone, which
-- every heartbeat waits behind; under the lock timeout below the script gives up with 55P03 and can
-- simply be run again. It leaves the migration's version row; before a build that carries it serves
-- once more, run its .up.sql statements by hand.
set lock_timeout = '2s';
drop trigger if exists server_processes_left on server_processes;
drop trigger if exists server_processes_joined on server_processes;
drop function if exists server_processes_membership_notify();
