-- 20261129073743_pull_request_window_facts.up.sql
-- replaces: 20261129073743_pull_request_window_facts.up.sql sha256:305963814a090589cdbea72cef30eab89bc7c0a9c70644200d1b099db84a7692
--
-- The merge window's facts of each pull request, beside its head row in pull_request_heads.
--   repo, number     the pull request; repo as DISPATCH_MERGE_WINDOW_REPOS names it.
--   head_sha         the head the draft flag was read at.
--   draft            whether it is a draft; null until an event or a read says.
--   queued           whether it is in the merge queue, as the newest read of the queue answered
--                    (delivery.WindowReconcile, readQueue); no event writes it.
--   queue_head       the head the queue read found when it recorded queued.
--   queue_request    the number of the newest queue move (enqueued, dequeued, synchronize) or
--                    base change (a current event or a read that finds a queued or waiting row on
--                    another base) that no read of the queue begun after it has answered yet, from
--                    the sequence merge_window_queue_requests; null when none is waiting. A read
--                    of the queue that names the pull request of every entry clears every number
--                    up to the sequence's value when the read began; a read that meets an entry
--                    with no pull request clears only the numbers of the rows its entries name.
--   queue_retry_at   a failed queue refresh does not retry before this time.
--   cross_repository whether its head branch is in another repository, a fork; null until an
--                    event or a read says.
--   stack_head, stack_base
--                    the head and base_ref the stack membership was read at: the stack is known
--                    at a head only where both match its head row.
--   stack_number, stack_base_ref
--                    the GitHub stack it is in and that stack's trunk; null, null: in no stack.
--   unread           each fact whose last read failed or, in a row an event created, that no
--                    event or read has given yet, until a read or an event carries that fact
--                    again: 'state', 'reviews', 'stack' and 'queue' at this release, and
--                    'approval_check' too since 20261207014407.
--   event_at         GitHub's updated_at of the newest pull_request event or read applied: an
--                    older one, delivered late or again, writes none of the head, draft, fork and
--                    stack facts it carries.
--   updated_at       when the newest of these was written: the row's insert, a pull_request
--                    event that applied, a review the window keeps (an approval, a request for
--                    changes or a dismissal), a reconcile read of the pull request written to the
--                    row, or the mark markUnread writes where such a read failed or found no pull
--                    request. No other write moves it: not a queue read, a mergeability repair,
--                    an approval check ask, nor any other unread mark. A reconcile read of the
--                    pull request that began before it writes none of what it read over it.
--
-- The failed checks of a head are no column here: pull_request_window_checks keeps them by head.
--
-- A new table and sequence: nothing existing is read, locked or rewritten, and the release before
-- this one neither reads nor writes them, so it rolls beside this one
-- (`internal/dispatch/store/README.md`).
-- replaces: 20261129073743_pull_request_window_facts.up.sql sha256:feb4b3348f96981583ff6be153a393bbd495d67b3c2e57e3e77e120db9a26473
-- replaces: 20261129073743_pull_request_window_facts.up.sql sha256:5376a163b02d2d74eba72eb67a582c79ff05950bcaa49cd30d238300848a167c
create sequence merge_window_queue_requests;

create table pull_request_window_facts (
    repo text not null,
    number integer not null,
    head_sha text not null,
    draft boolean,
    queued boolean not null default false,
    queue_head text not null default '',
    queue_request bigint,
    queue_retry_at timestamptz,
    cross_repository boolean,
    stack_head text not null default '',
    stack_base text not null default '',
    stack_number integer,
    stack_base_ref text,
    unread text[] not null default '{}',
    event_at timestamptz,
    updated_at timestamptz not null default now(),
    primary key (repo, number)
);

create trigger merge_window_notify_insert after insert on pull_request_window_facts
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_update after update on pull_request_window_facts
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_delete after delete on pull_request_window_facts
    referencing old table as changed for each statement execute function merge_window_notify();
