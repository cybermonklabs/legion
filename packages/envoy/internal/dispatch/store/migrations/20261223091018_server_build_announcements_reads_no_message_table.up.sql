-- 20261223091018_server_build_announcements_reads_no_message_table.up.sql
--
-- Each build the fleet announces says whether it reads any message table, beside the relation
-- kinds it writes as tuples (tuple_kinds, 20261115051200), so the release that drops the message
-- tables can read that every build a rollback could reach reads none of them.
--
--   reads_no_message_table   true where the announced build reads and writes no message table and
--                            no column that names a message, which every build that writes every
--                            plain-text post as a comment records for the commit its own process
--                            serves. Null for a row a build before it inserted, which reads them:
--                            null is what keeps the dropping release from dropping a table that
--                            the rollback target still reads.
--
-- A plain nullable add with no default is a catalog change that rewrites no row, so it holds
-- server_build_announcements (one row per announced build) ACCESS EXCLUSIVE for the moment of the
-- catalog write. The release before this one inserts naming `commit` and `tuple_kinds` and reads
-- named columns alone, so the two roll side by side, and a row it inserts during a roll or after a
-- rollback records nothing, which is true of it. Rolling back past this migration is an image
-- rollback alone; the column left behind is read by nothing.
set local lock_timeout = '500ms';

alter table server_build_announcements add column reads_no_message_table boolean;
