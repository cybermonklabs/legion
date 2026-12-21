-- 20261221060000_server_process_batched_flush.down.sql
--
-- Run only with every process of a build that writes the table stopped: with the table gone, its
-- admission, deregistration and prune fail.
drop table server_process_batched_flush;
