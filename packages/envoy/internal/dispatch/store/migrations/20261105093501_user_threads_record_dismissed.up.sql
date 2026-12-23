-- 20261105093501_user_threads_record_dismissed.up.sql
-- replaces: 20261105093501_user_threads_record_dismissed.up.sql sha256:fe361b795cd197510cfbed38efdec8b969a4547e7022d829a92aa26396bb7bd9
--
-- INFRA-450: a new write by somebody else brings a dismissed thread back, unread, and the
-- person's own reply does not - a reply they send from the Dismissed view leaves the thread
-- there. This replaces user_threads_record (0095) with the same function plus two assignments:
-- the statement that moves the other participants' replied_at also clears their dismissed_at and
-- increments their version. One statement, so a thread can never be left dismissed behind a
-- write by somebody else, which is what lets every read spell "dismissed" as `dismissed_at is
-- not null`. The writer's own row is the insert below, which touches neither column, so their
-- own reply leaves their own mark standing and their own version where it stood, which is what
-- keeps a reply they send from the Dismissed view there.
--
-- Both assignments are unconditional, and the increment has to be: every row this statement
-- reaches is one somebody else is writing in (login is distinct from v_writer), so every one of
-- them has gained a write the person may not have drawn, whatever that write's time or id. Two
-- writes can leave a column where it stood. An answer changed through 0096 carries a new time,
-- but passes the ask's own id as p_write, which last_reply_id already holds when the earlier
-- answer was the thread's newest write. A write stamped older than the row's replied_at moves
-- neither column, since both take the newer of the two. A version read off last_reply_id would
-- stand still across both, one read off replied_at across the second, and either would let a
-- dismissal that never drew the write bury it.
--
-- A write is stamped before its transaction commits, so before anybody else can see it. p_at is
-- the write's own time: now(), which is transaction_timestamp(), for a message; the clock at its
-- insert, under its owner lock, for a comment (0065), which can be later than its transaction's
-- start; and the answer's own time for an answer. This is the one statement of that
-- fact, which the Inbox's dismissal is built on: a dismiss that began later - and that
-- therefore cannot have seen this write - may carry a mark newer than it, so no comparison of
-- the two times can tell a person who had seen this write from one who could not have. The
-- clear below compares the mark with nothing for that reason, and the dismissal's own two
-- checks (inboxDismissMarkThreads and inboxDismissCheckAgentRoots, api/inbox_dismiss.go) point
-- here rather than saying it again.
--
-- Nor is there anything for the clear to protect: a trigger runs once, inside the writing
-- transaction, so every mark this statement can reach was written before this write committed,
-- by a dismiss that had not seen it. A dismiss that runs after this write but whose page did not
-- draw it is turned away by the version instead - its update writes only rows whose version is
-- still the one the list answered. The increment below and that update take the same row lock,
-- so whichever takes it second waits for the other to commit and then sees its write.
--
-- Its own migration, as each trigger of 0095-0097 is: `create or replace function` rewrites the
-- function's own pg_proc row. It takes no lock on user_threads, comments, asks or messages and
-- reads or rewrites none of their rows, so the window is one catalogue write and the triggers that
-- call it pick up the new body on their next statement.
--
-- Measured on this pod's test database: user_threads held 24 rows after the api suite's Inbox
-- seeds, the largest any one test's database held while
-- `go test ./internal/dispatch/api/ -run 'InboxRead|Replies|InboxRows'` ran (sampled every 0.3 s).
-- The window does not grow with that count: a function replacement reads no row of any size of
-- table.
--
-- Migrations `20261105093500_user_threads_dismissed_at` through
-- `20261105093507_user_agent_thread_dismissed_clear` are the Inbox's dismissal: a thread stays in a
-- person's Inbox, read or not, until they dismiss it.
--
-- Each up-file of 20261105093500 through 20261105093507 names the lock it takes and a row count
-- measured on a test database.
-- replaces: 20261105093501_user_threads_record_dismissed.up.sql sha256:937db1f169749956b0fceffdd344e3da34e3be11d634b7a1e1352e9e84f18cd4
-- replaces: 20261105093501_user_threads_record_dismissed.up.sql sha256:3874e0b78e822c096e027814eb7f8ca71a0db1a857883db10d83643ca9257678
create or replace function user_threads_record(
  p_thread uuid, p_kind text, p_author_kind text, p_author_id text, p_at timestamptz,
  p_write uuid, p_reply boolean, p_issue text, p_artifact uuid
) returns void language plpgsql as $$
declare
  v_writer text := case when p_author_kind = 'user' then user_threads_login(p_author_id) end;
  v_project text;
begin
  if p_issue is not null then
    select project_key into v_project from issues where key = p_issue;
  elsif p_artifact is not null then
    select project_key into v_project from artifacts where id = p_artifact;
  end if;
  if v_project is null then
    return;
  end if;
  if p_reply then
    update user_threads
    set replied_at = greatest(replied_at, p_at),
        last_reply_id = case when replied_at is null or p_at >= replied_at then p_write else last_reply_id end,
        dismissed_at = null,
        version = version + 1
    where thread_id = p_thread and login is distinct from v_writer;
  end if;
  if v_writer is not null then
    insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through)
    values (v_writer, p_thread, p_kind, v_project, p_issue,
            case when p_issue is null then p_artifact end, p_at)
    on conflict (login, thread_id) do update
      set read_through = greatest(user_threads.read_through, excluded.read_through);
  end if;
end;
$$;
