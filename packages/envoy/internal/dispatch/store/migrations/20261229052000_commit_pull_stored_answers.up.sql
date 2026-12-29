-- INFRA-3663: stored commit-to-pull-request answers and a paced read budget.
--
-- commit_pull_reads.answered_at: when the read that stored the answer ended, by the database's
--   clock. A result recorded at the commit a day or more after it makes the next results read ask
--   GitHub again (delivery.AnsweredCommitPulls), and the backstop reads the oldest answers first.
-- commit_pull_reads.reread_at: when the backstop last began to read the answer again
--   (delivery.MarkCommitPullReread), so an answer whose read failed or was paced goes behind the
--   others at the next turn.
-- commit_pull_account_rereads: when the backstop last began to read an answer of each account (the
--   repository owner, lowercased) again (delivery.MarkCommitPullReread). The backstop takes first
--   the accounts it took longest ago. It is kept apart from commit_pull_reads, whose rows a head
--   stored at the commit deletes, so that time outlives the answer it was taken for: one row per
--   account the backstop has taken.
-- An answer naming no pull request headed at its commit, made while pull request events arrive, is
--   stored until 9999-12-31 00:00Z (delivery.CommitPullHeldForGood): a head stored at the commit ends
--   it. It is held so only while its commit has a result recorded in the last 30 days; otherwise it
--   is held 36 to 72 h from answered_at (delivery.AnsweredCommitPulls). This migration leaves each
--   hold the release before it stored as it was, with its own end and no answered_at: only a read
--   that answers again stores a hold for good, so no hold ends later than that release set it.
-- commit_pull_read_minutes: the permits each GitHub App installation's commit-pulls reads took in
--   each minute of the database's clock, one for each request sent with that installation's token
--   (delivery.TakeCommitPullRead). A request is sent only while the 63 minutes up to its own hold
--   fewer than 2,000.
-- commit_pull_answer_rereads: when the backstop last took a turn, so it runs once an hour.
-- The index on check_results(commit_sha, created_at) that both reads use is built CONCURRENTLY by
--   20261229052001, outside a transaction, so this migration's short lock on commit_pull_reads
--   does not wait on a scan of check_results.
--
-- The release before this one neither reads nor writes the new columns or tables. It holds a
-- 9999-12-31 row as it held its own long holds; the down migration turns them into 72 h holds.
alter table commit_pull_reads add column answered_at timestamptz;

alter table commit_pull_reads add column reread_at timestamptz;

update commit_pull_reads set not_before = '9999-12-31 00:00:00+00', answered_at = now()
where answered and not_before > now() + interval '2 hours';

create table commit_pull_read_minutes (
    installation bigint not null,
    minute timestamptz not null,
    used bigint not null check (used > 0),
    primary key (installation, minute)
);

create table commit_pull_answer_rereads (
    name text primary key,
    released_at timestamptz not null
);

create table commit_pull_account_rereads (
    account text primary key,
    reread_at timestamptz not null
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (answered_at, reread_at) on public.commit_pull_reads to dispatch_reader;
    grant select (installation, minute, used) on public.commit_pull_read_minutes to dispatch_reader;
    grant select (name, released_at) on public.commit_pull_answer_rereads to dispatch_reader;
    grant select (account, reread_at) on public.commit_pull_account_rereads to dispatch_reader;
  end if;
end
$$;
