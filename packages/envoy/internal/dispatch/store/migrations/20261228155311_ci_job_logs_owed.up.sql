-- 20261228155311_ci_job_logs_owed.up.sql
-- The workflow jobs whose log Dispatch reads once for GitHub's rate refusals, and the jobs it reads
-- as unknown without a download (cievents.JobLogOwedHandler): a job the CI lane delivers completed
-- failed or timed out, or whose refusal receipt (its last step's expanded name) counts a refusal,
-- says lost or says unknown, is owed a download (download true); a job cancelled after a step ran
-- with no receipt, or one that did not fail whose receipt step gave none (receipt 'missing'), is
-- owed only an unread line (download false). A later delivery of the job with a usable receipt
-- turns a row owed no download into a download. A GitHub refusal of an Actions job's token, or of
-- an App token a job mints, lives only in the job's log; the receipt says whether the log holds
-- them whole (joblogrefusals: clean only at '0 whole' with no record).
--
-- One row a job, keyed by its id, so a second delivery of the same completion owes nothing more.
-- A reader claims a row (claimed_at) before its log is asked for and finishes it with a result
-- (result, done_at) after its lines are written; the first finish wins. A row claimed the reader's
-- lease ago or longer with no result (a process stopped between the claim and the finish) is
-- claimed again at the claim's expiry, so a job's log is read whole at most once and downloaded
-- once more per such stop. A rate limit, or the hourly cap of an installation's downloads, gives a
-- claimed row back (claimed_at null). The reader deletes finished rows a week after they were owed
-- (joblogrefusals.Reader).
--
-- ci_job_log_downloads counts the log downloads of each repository owner (one App installation)
-- in each clock hour: the reader takes one before each download, and a take past the cap takes
-- none (joblogrefusals.HourlyCap), so the processes that read logs share one count.
--
-- dispatch_reader reads every column of both (no column holds a secret: a job's ids, repository,
-- times, receipt and result; an owner's hourly download count), granted where the role exists, as
-- 20261227104800_dispatch_reader_run_report_columns grants its columns.
--
-- It creates two tables and their indexes, grants their columns, and takes no existing table's
-- lock.
create table ci_job_logs_owed (
  job_id bigint primary key,
  repo text not null,
  run_id bigint not null,
  run_attempt bigint not null,
  owed_at timestamptz not null default now(),
  download boolean not null default true,
  receipt text,
  job_started_at timestamptz,
  job_completed_at timestamptz,
  claimed_at timestamptz,
  result text check (result in ('refused', 'clean', 'gone', 'too_large', 'unread', 'marks_lost', 'no_receipt', 'log_alone')),
  done_at timestamptz,
  check ((result is null) = (done_at is null))
);
-- The reader's claim reads the rows with no result oldest first (joblogrefusals.Reader.claim), and
-- its delete of the finished rows past their keep reads the rows by owed_at.
create index ci_job_logs_owed_unread on ci_job_logs_owed (owed_at, job_id) where result is null;
create index ci_job_logs_owed_owed_at on ci_job_logs_owed (owed_at);
create table ci_job_log_downloads (
  owner text not null,
  hour timestamptz not null,
  downloads bigint not null check (downloads >= 0),
  primary key (owner, hour)
);
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (claimed_at, done_at, download, job_completed_at, job_id, job_started_at, owed_at,
    receipt, repo, result, run_attempt, run_id) on public.ci_job_logs_owed to dispatch_reader;
  grant select (downloads, hour, owner) on public.ci_job_log_downloads to dispatch_reader;
end
$$;
