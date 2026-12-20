-- 20261129143843_merge_window_verdicts.up.sql
-- replaces: 20261129143843_merge_window_verdicts.up.sql sha256:d8213ceb2b170b3a9a9d292b59830d2e691451c8f87048d55e915fb0c68030ae
--
-- The merge window's posted verdicts: the merge-window check run Dispatch last posted to each
-- head, which the window's evaluator compares a new verdict with.
--   repo            the repository, as DISPATCH_MERGE_WINDOW_REPOS names it.
--   head_sha        the commit the check run is on.
--   check_run_id    GitHub's id of the run, which a summary-only change patches.
--   conclusion      success or failure.
--   title           the run's title.
--   summary_sha256  the hex SHA-256 of the run's summary.
--   posted_at       when GitHub answered the create or the patch that wrote the row.
--
-- The evaluator records a verdict after GitHub answers; before a new create request it can
-- mark an existing verdict unconfirmed until GitHub's answer is known.
-- No trigger: the evaluator writes it, and a notify would wake the evaluator for its own write.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one
-- (`internal/dispatch/store/README.md`).
-- replaces: 20261129143843_merge_window_verdicts.up.sql sha256:d52a348b2649f9bdc2257658a47d291d24ba79b0c9f92b1e0b4744424079b2c3
create table merge_window_verdicts (
    repo text not null,
    head_sha text not null,
    check_run_id bigint not null,
    conclusion text not null check (conclusion in ('success', 'failure')),
    title text not null,
    summary_sha256 text not null,
    posted_at timestamptz not null,
    primary key (repo, head_sha)
);
