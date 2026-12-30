-- INFRA-3663: stored commit-to-pull-request answers and a paced read budget.
--
-- commit_pull_reads.answered_at: when the read that stored the answer ended, by the database's
--   clock. A result recorded at the commit a day or more after it makes the next results read ask
--   GitHub again while the hold would otherwise stand. Existing holds keep their deadlines.
-- commit_pull_read_minutes: the permits each GitHub App installation's commit-pulls reads took in
--   each minute of the database's clock, one for each request sent with that installation's token
--   (delivery.TakeCommitPullRead). A request is sent only while the 63 minutes up to its own hold
--   fewer than 2,000.
-- The index on check_results(commit_sha, created_at) used by AnsweredCommitPulls is built CONCURRENTLY by
--   20261230123827, outside a transaction, so this migration's short lock on commit_pull_reads
--   does not wait on a scan of check_results.
alter table commit_pull_reads add column answered_at timestamptz;

create table commit_pull_read_minutes (
    installation bigint not null,
    minute timestamptz not null,
    used bigint not null check (used > 0),
    primary key (installation, minute)
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (answered_at) on public.commit_pull_reads to dispatch_reader;
    grant select (installation, minute, used) on public.commit_pull_read_minutes to dispatch_reader;
  end if;
end
$$;
