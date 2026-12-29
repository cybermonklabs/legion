-- 20261229043658_ci_repair_outbox.down.sql
--
-- Roll back every process of the release that writes ci_repair_outbox before running this file.
drop table ci_repair_outbox;
