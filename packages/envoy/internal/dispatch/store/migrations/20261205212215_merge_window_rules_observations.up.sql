-- 20261205212215_merge_window_rules_observations.up.sql
--
-- The merge window's rules observation of each repository DISPATCH_MERGE_WINDOW_REPOS names
-- (mergewindow.RulesObservation, dispatch://INFRA-7889): whether GitHub requires the merge-window
-- check on the window's trunk, bound to the App the window's evaluator posts it as. A merge_after
-- write and each order judgment of the window are enforced only while it is (mergewindow.CoverageOf).
-- The reconcile writes the rules half at each rules read of a repository (delivery.WindowReconcile):
--   repo              the repository, as DISPATCH_MERGE_WINDOW_REPOS names it.
--   trunk             the ref read, refs/heads/ and the default branch the read was of.
--   known             whether the read answered; false clears the three facts below.
--   unread            what the read that did not answer met; '' for one that answered.
--   required_check    whether an active required_status_checks rule there requires merge-window.
--   integration_id    the App such a rule binds merge-window to: of several, the writer's App
--                     where one binds it, else the first App bound, else 0; 0 for none.
--   observed_at       when the read was made; null before the first.
-- The evaluator writes the writer half at each pass (mergewindow.Evaluator):
--   writer_app_id     the App its check token is of (GitHub's GET /app); 0 before its first pass.
--   writer_revision   the commit of its build; '' for an unstamped build.
--   writer_seen_at    when its last pass ran; null before the first.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one (cmd/dispatch/README.md, "Database
-- migrations"). A writer half of the release before is none, so the window reads not enforced
-- until this release's evaluator has passed. It carries no merge_window_notify trigger: the
-- evaluator writes its half at every pass and must not wake itself, and the reconcile notifies
-- the evaluator itself when a rules read changes the facts. The census answers 0.
create table merge_window_rules_observations (
    repo text primary key,
    trunk text not null default '',
    known boolean not null default false,
    unread text not null default 'not read yet',
    required_check boolean not null default false,
    integration_id bigint not null default 0,
    observed_at timestamptz,
    writer_app_id bigint not null default 0,
    writer_revision text not null default '',
    writer_seen_at timestamptz
);
