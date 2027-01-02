-- 20270102120000_verification_logged_runs.up.sql: the Dispatch verification writer's record of the
-- run it logged last at each head.
--
-- verification_logged_runs holds, for each repository and head, the confirmed run of Dispatch
-- verification that the writer last logged as `dispatch: verification: posted the check run`: its
-- GitHub check run id, conclusion, title, summary digest and decision revision, as the publisher's
-- journal (check_run_verdicts) held them. After each publish step the writer logs each planned
-- head whose confirmed journal row differs from this record, and then records that row, so each
-- post is logged once: a post whose read failed after GitHub took it is logged by the round that
-- retries its head.
--
-- Locks. This file makes a new table alone and locks no table that stands before it.
--
-- The way back is an image rollback alone: the release before reads and writes none of this. The
-- down file drops the table.
create table verification_logged_runs (
    repo text not null,
    head_sha text not null,
    check_run_id bigint not null,
    conclusion text not null,
    title text not null,
    summary_sha256 text not null,
    decision_revision bigint not null,
    primary key (repo, head_sha)
);

-- The read login reads the table whole: it holds no secret.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (repo, head_sha, check_run_id, conclusion, title, summary_sha256, decision_revision)
      on verification_logged_runs to dispatch_reader;
  end if;
end
$$;
