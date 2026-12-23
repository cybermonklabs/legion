-- 20261129073059_pull_request_reviews.up.sql
-- replaces: 20261129073059_pull_request_reviews.up.sql sha256:42027d81ba3ac4fd7c2f162dd60aac0d6746ec247a0e8dda648e9c907c2efecb
--
-- The merge window's reviews: each reviewer's latest opinion of a pull request, which says
-- whether an approval stands on the pull request's head.
--   repo, number   the pull request, its repository as DISPATCH_MERGE_WINDOW_REPOS spells it, which
--                  can differ in letter case from the spelling its pull_request_heads row keeps.
--   reviewer       the review's author, as GraphQL spells the login: an App's `name[bot]` is
--                  `name` (delivery/window_facts.go, windowReviewer).
--   review_id      GitHub's id of the review; with submitted_at, the order two opinions of one
--                  reviewer are kept in (delivery/window_facts.go, writeWindowReview).
--   state          'APPROVED', 'CHANGES_REQUESTED', or 'DISMISSED' once GitHub dismissed it.
--   commit_sha     the commit the review was given on.
--   write_access   whether a writers-only read of GitHub answered this opinion
--                  (latestOpinionatedReviews(writersOnly: true), delivery.WindowReconcile): the
--                  one evidence the window takes that the reviewer can write to the repository,
--                  as GitHub counts an approval only from such an account. An approval counts only
--                  where it is true. An opinion a review event recorded is false until such a read
--                  answers it, since a review event proves no write access.
--
-- merge_window_notify() is the trigger function that wakes the merge window's evaluator: a
-- statement trigger that calls it notifies the channel dispatch_merge_window
-- (mergewindow.MergeWindowChannel), which the evaluator listens on, when its statement changed a
-- row. The five fact tables, pull_request_reviews, merge_window_merge_groups,
-- merge_window_repositories, pull_request_window_facts and pull_request_window_checks, each carry
-- it as three statement triggers, one per kind of write, each naming the rows it changed `changed`
-- (Postgres allows a transition table only on a trigger of one event), so a statement that changed
-- no row, an update that matched none or an insert that found its row already there, wakes no one.
-- `20261217165232_merge_window_events` gave merge_window_events and merge_window_dispatch_changes
-- one insert trigger each. The window's other tables carry none.
--
-- A new table and function: nothing existing is read, locked or rewritten, and the release before
-- this one neither reads nor writes them, so it rolls beside this one
-- (`internal/dispatch/store/README.md`).
-- replaces: 20261129073059_pull_request_reviews.up.sql sha256:9f52586e45acd5e70ee05abdb201c5762333c0f856e4ce98abc8465ea646721b
-- replaces: 20261129073059_pull_request_reviews.up.sql sha256:e074e6e46cd8165e687448904728c6d0f2fa2f654d490983567a25360e638ffa
create table pull_request_reviews (
    repo text not null,
    number integer not null,
    reviewer text not null,
    review_id bigint not null,
    state text not null check (state in ('APPROVED', 'CHANGES_REQUESTED', 'DISMISSED')),
    commit_sha text not null,
    submitted_at timestamptz not null,
    write_access boolean not null default false,
    primary key (repo, number, reviewer)
);

create function merge_window_notify() returns trigger language plpgsql as $$
begin
    if exists (select from changed) then
        perform pg_notify('dispatch_merge_window', '');
    end if;
    return null;
end;
$$;

create trigger merge_window_notify_insert after insert on pull_request_reviews
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_update after update on pull_request_reviews
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_delete after delete on pull_request_reviews
    referencing old table as changed for each statement execute function merge_window_notify();
