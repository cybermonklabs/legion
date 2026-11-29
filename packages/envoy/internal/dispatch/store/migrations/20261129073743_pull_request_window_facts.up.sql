-- 20261129073743_pull_request_window_facts.up.sql
--
-- The merge window's facts of each pull request, beside its head row in pull_request_heads.
--   repo, number     the pull request; repo as DISPATCH_MERGE_WINDOW_REPOS names it.
--   head_sha         the head the draft and queue facts were read at.
--   draft            whether it is a draft; null until an event or a read says.
--   queued           whether it is in the merge queue.
--   cross_repository whether its head branch is in another repository, a fork; null until an
--                    event or a read says.
--   failed_checks    every failed or cancelled check run and failed status at checks_head.
--   checks_head      the head those checks were read at; empty while none was.
--   stack_head, stack_base
--                    the head and base_ref the stack membership was read at: the stack is known
--                    at a head only where both match its head row.
--   stack_number, stack_base_ref
--                    the GitHub stack it is in and that stack's trunk; null, null: in no stack.
--   stack_read_at    when the stack was read.
--   unread           each of 'state', 'reviews', 'checks', 'stack' and 'queue' whose last read
--                    failed, until a read or an event carries that fact again.
--   event_at         GitHub's updated_at of the newest pull_request event or read applied: an
--                    older one, delivered late or again, writes none of the head, draft, fork and
--                    stack facts it carries.
--   queue_event_at   the same time of the newest queue move or read applied: only some events
--                    carry the queue place, so it is ordered apart from the others.
--   read_at          when the reconcile last read the pull request.
--   updated_at       the last write; a reconcile read that began before it writes nothing over it.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one (cmd/dispatch/README.md, "Database
-- migrations"). The census answers 0.
create table pull_request_window_facts (
    repo text not null,
    number integer not null,
    head_sha text not null,
    draft boolean,
    queued boolean not null default false,
    cross_repository boolean,
    failed_checks text[] not null default '{}',
    checks_head text not null default '',
    stack_head text not null default '',
    stack_base text not null default '',
    stack_number integer,
    stack_base_ref text,
    stack_read_at timestamptz,
    unread text[] not null default '{}',
    event_at timestamptz,
    queue_event_at timestamptz,
    read_at timestamptz,
    updated_at timestamptz not null default now(),
    primary key (repo, number)
);

create trigger merge_window_notify after insert or update or delete on pull_request_window_facts
    for each statement execute function merge_window_notify();
