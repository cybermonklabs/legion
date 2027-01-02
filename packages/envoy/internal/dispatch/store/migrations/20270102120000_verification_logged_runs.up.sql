-- The verification writer saves the post it hands off, including each pull request's own
-- revision. It matches handed records against the publisher's confirmed journal and emits the
-- lines before it writes the receipt. A receipt write can be retried with the same lines.
-- Both tables are new, so this migration locks no existing table.
--
-- The way back is an image rollback alone: the release before reads and writes none of this. The
-- down file drops both tables.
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

create table verification_handed_posts (
    id bigint generated always as identity primary key,
    repo text not null,
    head_sha text not null,
    app_id bigint not null,
    conclusion text not null,
    title text not null,
    summary_sha256 text not null,
    decision_revision bigint not null,
    pull_revisions jsonb not null,
    attempt_id bigint,
    unique (repo, head_sha, app_id, conclusion, title, summary_sha256, decision_revision)
);

-- The read login gets column-level access to every column of both tables.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (repo, head_sha, check_run_id, conclusion, title, summary_sha256, decision_revision)
      on verification_logged_runs to dispatch_reader;
    grant select (id, repo, head_sha, app_id, conclusion, title, summary_sha256, decision_revision, pull_revisions, attempt_id)
      on verification_handed_posts to dispatch_reader;
  end if;
end
$$;
