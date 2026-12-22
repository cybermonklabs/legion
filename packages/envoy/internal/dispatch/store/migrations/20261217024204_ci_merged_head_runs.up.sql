-- replaces: 20261217024204_ci_merged_head_runs.up.sql sha256:09bf631bed45eece331c2a4f65216dc896b4ba797cc07c20713e9d79bde02772
-- replaces: 20261217024204_ci_merged_head_runs.up.sql sha256:b7125e798af3e8a9e6b1b653e5e17cf8d92d6de8ea9371129c0c8ac640251245
-- 20261217024204_ci_merged_head_runs.up.sql
--
-- The CI runs of each merged pull request's final head, kept past the 7 days the listener's CI
-- record (envoy_ci_state) holds them. One row per run name of a head: the run the record holds
-- under that name, folded with what the row held before as the settler folds the record's keys
-- (cistore.MergeStates), so a row moves only to a run that ranks higher. The intake writes them
-- (delivery.RecordMergedHeadCI): at a merge, and again at each later settlement of the merged head.
--   repo          the repository, owner/name, as its first writer spelled it. Every reader and
--                 writer compares it without case, as the listener keys a record under each
--                 spelling a webhook carries.
--   head_sha      the merged pull request's final head.
--   check_key     the record's key of the run's name (contracts.CheckNameKey).
--   name          the run's name as the record holds it.
--   check_run_id  GitHub's id of the run.
--   status        queued, in_progress or completed.
--   conclusion    GitHub's conclusion, '' until the run completes.
--   url           the run's page.
--   app_id        the id of the GitHub App that made the run, '' where the record named none.
--   observed_at   the record's observed_at as written: completed_at for a completed run.
--   pull_request  the number of the pull request whose write left the row.
--   source        what wrote the row: merge or settlement.
--   written_at    the start of the transaction that wrote the row (now()).
--
-- A new table and its index: nothing existing is read, locked or rewritten, and the release before
-- this one neither reads nor writes it, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases"). Rolling back past it is an image
-- rollback alone: an earlier build ignores the table.
create table ci_merged_head_runs (
    repo text not null,
    head_sha text not null,
    check_key text not null,
    name text not null,
    check_run_id bigint not null,
    status text not null,
    conclusion text not null,
    url text not null,
    app_id text not null,
    observed_at text not null,
    -- pull_request stays integer: it holds a pull_request_heads number, which is integer.
    -- squawk-ignore prefer-bigint-over-int
    pull_request integer not null,
    source text not null,
    written_at timestamptz not null default now()
);

create unique index ci_merged_head_runs_key on ci_merged_head_runs (lower(repo), head_sha, check_key);
