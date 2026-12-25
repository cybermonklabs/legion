-- 20261224221846_ci_job_logs_owed.up.sql
-- The workflow jobs whose log Dispatch reads once for GitHub's rate refusals: each job the CI lane
-- delivers completed with the conclusion failure or timed_out, cancelled after one of its steps
-- ran, or with a run of the step that marks a refusal a script met and carried on from
-- (cievents.JobLogOwedHandler). A GitHub refusal of an Actions job's
-- token, or of an App token a job mints, lives only in the job's log.
--
-- One row a job, keyed by its id, so a second delivery of the same completion owes nothing more.
-- read_at is set in the transaction that takes the row, before the log is asked for, so a read cut
-- short by a stop is not asked again: a job's log is read at most once. A rate limit that kept the
-- read from being sent gives the row back unread. The reader deletes read rows a week after they
-- were owed (joblogrefusals.Reader).
--
-- It creates one table and its two indexes and takes no existing table's lock.
create table ci_job_logs_owed (
  job_id bigint primary key,
  repo text not null,
  run_id bigint not null,
  run_attempt bigint not null,
  owed_at timestamptz not null default now(),
  read_at timestamptz
);
-- The reader's claim reads the unread rows oldest first (joblogrefusals.Reader.claim), and its
-- delete of the read rows past their keep reads the rows by owed_at.
create index ci_job_logs_owed_unread on ci_job_logs_owed (owed_at, job_id) where read_at is null;
create index ci_job_logs_owed_owed_at on ci_job_logs_owed (owed_at);
