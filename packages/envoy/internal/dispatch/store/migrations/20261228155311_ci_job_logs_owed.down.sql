-- The rollback an operator runs by hand. The previous release reads none of what this drops; it
-- loses the record of which jobs' logs were read, so a later release reads again the logs of the
-- jobs a redelivery owes.
drop table ci_job_log_downloads;
drop table ci_job_logs_owed;
