-- 20261129192543_pull_request_window_checks.up.sql
-- replaces: 20261129192543_pull_request_window_checks.up.sql sha256:617ee031f188674d66b54a68c3a4b916d8fb2debce52bda2fa55f1b4e9b88c76
--
-- The merge window's checks of each pull request head: one row per head that a checks
-- settlement or a read of the listener's CI record reached, kept by head so a settlement that
-- arrives before the push that made its head the pull request's is there when the push comes.
--   repo, number, head_sha
--                    the pull request, repo as DISPATCH_MERGE_WINDOW_REPOS names it, and the head.
--   settlement       every observation of the head's checks reduced into one, in the shape of a
--                    settlement (cistore.Summary): the newest run of each check name; the newest
--                    run of each check name by each App (CheckRunsByApp), kept only where the two
--                    lists differ; the failed and cancelled checks; the commit statuses; and the
--                    generation and snapshot of the last observation applied whole
--                    (delivery/window_checks.go, reduceWindowChecks).
--   failed_checks    every failed or cancelled check and failed status of settlement, sorted
--                    (cistore.Summary.FailedChecks).
--   unread           the reconcile's last read of the head's CI record failed or found none, and
--                    no settlement or record has come since.
--   updated_at       when a settlement or a record last changed the row; an unread mark leaves
--                    it. A read of the CI record that began before the row's last write marks
--                    nothing: it compares the row's version (20261213070000).
--
-- A complete read of a repository by the merge window (delivery's WindowReconcile.repository)
-- deletes each row whose head is not an open pull request's head and whose updated_at is more than
-- delivery's windowReplayHorizon before that read's merge-queue query began.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one
-- (`internal/dispatch/store/README.md`).
-- replaces: 20261129192543_pull_request_window_checks.up.sql sha256:14a701f0006ff435b44453ab64bf57e2123f29bef75c922c152ba4d8d53ad325
-- replaces: 20261129192543_pull_request_window_checks.up.sql sha256:1499660834efe3d61cf54580dffccbc0ad99983a1ba852ca8e1bab272f8c9ffe
create table pull_request_window_checks (
    repo text not null,
    number integer not null,
    head_sha text not null,
    settlement jsonb not null,
    failed_checks text[] not null,
    unread boolean not null default false,
    updated_at timestamptz not null default now(),
    primary key (repo, number, head_sha)
);

create trigger merge_window_notify_insert after insert on pull_request_window_checks
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_update after update on pull_request_window_checks
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_delete after delete on pull_request_window_checks
    referencing old table as changed for each statement execute function merge_window_notify();
