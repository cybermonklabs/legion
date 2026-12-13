-- 20261213173553_server_process_file_removal.up.sql
-- Adding a column would lock server_processes, the registry that every page reads. This table
-- has no foreign key, so its creation takes no lock on the registry or any other existing table.
-- It starts empty, with no read of server_processes and no backfill.
--
-- A live process with no row here is an earlier build: its upload takes no hash lock and does
-- not put the object again if a removal intervened. While such a process has heartbeated within
-- store.OwnerLockLegacyWindow, processes.EarlierFileRemoval holds the removal pass so it cannot
-- leave an upload's committed version naming an object the bucket no longer holds. This build
-- registers its row with the other feature rows, and deregistration and prune delete it.
create table server_process_file_removal (
  instance uuid primary key
);
