-- 20261217164140_head_approvals.up.sql
--
-- A session's approval of a pull request's head, which stands for the approval of a head that no
-- Legion issue owns (POST /api/v2/head-approvals, `dispatch approve-head`):
--   repo, number   the pull request, as pull_request_heads names one.
--   head_sha       the 40-hex head the session approved, the pull request's head when it was
--                  recorded. An approval of one head says nothing of another.
--   session        the session that recorded it, the one its broker-issued token proved. A
--                  session that wrote the pull request is refused by the route, never here.
--   actor          the actor as stored everywhere else.
--   event_seq      0: no event names a head approval. A head that no Legion issue owns has no
--                  issue, document or project row to append one on; a reader names the row by its
--                  id (head_approvals:<id>).
-- Nothing updates or deletes a row: a session approves a head once, and the same approval again
-- finds its row (the unique key).
--
-- The table carries merge_window_notify()'s three statement triggers, as the window's own tables
-- do (20261129073059_pull_request_reviews), so a new row wakes the window's evaluator, and an
-- approval recorded again, which inserts nothing, wakes no one.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one (cmd/dispatch/README.md, "Database
-- migrations"). Rolling back past it is an image rollback alone.
create table head_approvals (
    id uuid primary key default gen_random_uuid(),
    repo text not null,
    -- A pull request's number, typed as pull_request_heads and pull_request_reviews type it.
    -- squawk-ignore prefer-bigint-over-int
    number integer not null check (number > 0),
    head_sha text not null check (head_sha ~ '^[0-9a-f]{40}$'),
    session text not null check (session <> ''),
    actor jsonb not null,
    created_at timestamptz not null default now(),
    event_seq bigint not null default 0,
    unique (repo, number, head_sha, session)
);

create trigger merge_window_notify_insert after insert on head_approvals
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_update after update on head_approvals
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_delete after delete on head_approvals
    referencing old table as changed for each statement execute function merge_window_notify();
