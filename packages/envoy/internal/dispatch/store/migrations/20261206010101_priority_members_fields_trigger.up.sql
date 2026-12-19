-- replaces: 20261206010101_priority_members_fields_trigger.up.sql sha256:d94c2f9e701db84ac90696cdf32c315f5eed7a89f33fe1b58a2fdb4e6b9012ef
-- replaces: 20261206010101_priority_members_fields_trigger.up.sql sha256:66c90a6f6f57cccf3c7a8a5145f7c2b268f17b17307f71005667e634e9394cba
-- replaces: 20261206010101_priority_members_fields_trigger.up.sql sha256:7884190f71afb0ac734d3b90594ecf29aef93f7dd719a1a71566904320f89127
-- replaces: 20261206010101_priority_members_fields_trigger.up.sql sha256:c74185ccf9d930f1585203654a199cd61a75138f7777fa541ab35a9831bd386c
-- 20261206010101_priority_members_fields_trigger.up.sql — the three deferred constraint triggers on
-- `issues` that keep the values 20261206010100 stores on `priority_members` equal to its issue's,
-- and keep no row of an issue that is gone, the immediate twins of the four deferred triggers
-- 20261203101732 and 20261205103100 put on `issues`, whose recomputes take the table's lock
-- exclusive, and the function of `events_session_title` that takes the lock before the session's
-- title row.
--
--   - `issues_priority_members_fields`: after an update that changes `project_key`, `status`,
--     `closed_at` or whether `claimed_by` is null, it writes the four onto that issue's rows.
--   - `issues_priority_members_pair`: after an update that changes `last_seq`, `last_event_at` or
--     `last_event_at_seq`, which every event append makes whichever build appends
--     (events/broker.go), it writes the three onto that issue's rows.
--   - `issues_priority_members_delete`: after a delete of an issue, it deletes that issue's rows.
--   - `issues_priority_members_insert_exclusive` and `issues_priority_members_parent_exclusive`:
--     on the same writes as `issues_priority_members_insert` and `issues_priority_members_parent`,
--     with their columns and their `when` conditions, they mark the transaction to take the lock
--     exclusive at its commit (priority_members_mark_exclusive, 20261206010000).
--     `issues_issue_resolved_insert_exclusive` and `issues_issue_resolved_update_exclusive` mark it
--     so on the same writes as `issues_issue_resolved_insert` and `issues_issue_resolved_update`
--     (20261205103100), whose `issue_resolved_recompute` takes the same lock exclusive.
--   - `events_session_title` (20261117100015) is replaced by the same function that first takes
--     the lock as the three triggers above take it (priority_members_lock_shared), and only then
--     upserts the session's row of `session_titles`, so no transaction holds a session's title row
--     while it waits for the lock.
--
-- The title's function is replaced here, in the transaction that creates the first triggers that
-- take the lock shared and the last twins, and not before it. Before this commit no trigger takes
-- the lock shared and the title takes no lock, as before this release. A title that took the lock
-- before the twins on `issues` existed would take it shared in a transaction whose recompute,
-- queued after the title (an append, then a child made under a member), then asks for it
-- exclusive, and two such transactions, or one beside a comment of the same session, deadlock.
-- The twins on `priority_tuples` and on `issue_components` are 20261206010000's and
-- 20261206010001's, which sort before this migration, so from this commit on every trigger that
-- takes the lock exclusive has its twin, and every stop of the deploy keeps the lock's order.
-- The lock commentary below owns the modes and ordering.
--
-- Every statement here is a `set`, `create trigger` or `create function`, so no existing row is
-- read or rewritten.
-- `create trigger` takes SHARE ROW EXCLUSIVE on `issues` (waits for writers only, never for
-- readers), under a 500ms `lock_timeout` shorter than `deadlock_timeout`, and this migration locks
-- no other existing table, for the reason 20261206010100 gives; `create or replace function` locks
-- the function alone, not `events`, whose trigger keeps its definition and calls the new body from
-- the next firing on. Between 20261206010100 and this migration an update of the fields or the
-- pair fires neither trigger, so the fill (20261206010102) waits for every transaction older than
-- its progress row, which this migration's commit precedes.
--
-- Projection, read cutover, census comparison and rollback:
-- 20261206010100_priority_members_fields.up.sql. Fill operation:
-- 20261206010102_priority_members_fields_fill.up.sql.
-- None of the three deferred triggers inserts a row: priority_members_recompute alone does.
-- Each fires at commit in write order, so the last writes what the transaction leaves.
-- TestADeletedIssueLeavesNoRowOfPriorityMembers holds the deletion rule.
--
-- The lock of `priority_members`: every writer of the table takes the advisory transaction lock
-- that `priority_members_lock` spells (`hashtext('dispatch-priority-members'), 0`) before it reads
-- a source row, and holds it to the end of its transaction.
-- `priority_members_recompute` and `issue_resolved_recompute`, whichever trigger calls them, and
-- each batch of the four fills (the membership's, the fields', the order's and `issue_resolved`'s)
-- take it exclusive: two recomputes each read what the other may write, so they run one after the other,
-- and a recompute deletes and inserts the rows of every issue it reaches, which no other writer
-- may update beside it.
-- The three triggers of `20261206010101`, and the rank's that a later release added in
-- `20261206095643`, take it shared
-- (`priority_members_lock_shared`): each
-- writes only the rows of the one issue whose `issues` row the write that fired it holds, so two
-- of them over one issue already run one after the other on that row, and two over two issues
-- write no row in common.
-- So appends that commit at once do not wait for each other, and each waits only for a recompute
-- or a fill batch: a recompute that read the issue before the write committed has committed before
-- the trigger updates the issue's rows, and one that runs after it reads the write.
-- Those four triggers and `priority_members_recompute` take it through `priority_members_trigger_lock`, which first refuses any isolation but
-- READ COMMITTED, whose fresh snapshot after the wait shows them the rows a writer committed while
-- they waited; every write of the server runs under it.
-- `events_session_title` takes the lock too, as `priority_members_lock_shared` takes it, before it
-- upserts the session's row of `session_titles` (20261206010101_priority_members_fields_trigger.up.sql).
-- Its trigger's `WHEN` (`20261117100015`) reads the actor alone, not the event's owner, so every
-- event a session appends with a title in its origin takes the lock at its commit, whatever its
-- owner: an issue, a document, a project, or none (a message to a session, a priority's write;
-- the broker's owner-key function in `internal/dispatch/events/broker.go`).
-- So a message, a document's event or a project's event of an agent waits at its commit, as an
-- append to an issue does, for each recompute and each batch of the fills that holds the lock or
-- asked for it first, the fields fill's last batch included, which reads all of `priority_members`
-- to delete the rows whose issue is gone; in a transaction a twin marked, the title takes the lock
-- exclusive and waits for every holder.
-- An event of a person takes the lock only where it is an issue's, through
-- `issues_priority_members_pair`; an event of a session takes it at its commit whatever its owner
-- and whether or not its origin carries a title, through `kept_values_settle` (`20261218171501`),
-- and so does a person's write of a read mark, a Clear or a read-by-id row, and a delete of a
-- direct message or an update of its `created_at`, `author`, `in_reply_to`, `target` or
-- `issue_key`, each of which owes a kept unread count.
--
-- A transaction waits for the lock once, at the first of its triggers that takes it, and in the
-- strongest mode any of them takes.
-- Each write that queues a deferred trigger whose function takes the lock exclusive also fires an
-- immediate twin, on the same table and columns with the same `WHEN` condition, which sets the
-- transaction-local setting `dispatch.priority_members_exclusive` (`set_config(…, true)`):
-- `issues_priority_members_insert_exclusive`, `issues_priority_members_parent_exclusive`,
-- `issues_issue_resolved_insert_exclusive` and `issues_issue_resolved_update_exclusive`
-- (`20261206010101`), `priority_tuples_priority_members_exclusive` (`20261206010000`), and
-- `issue_components_issue_resolved_exclusive` and
-- `issue_components_issue_resolved_moved_exclusive` (`20261206010001`).
-- `priority_members_lock_shared` takes the lock exclusive in a transaction that set it, so a
-- transaction whose first trigger takes it shared and a later one exclusive (a status move or an
-- append, then a child made, a reparent or an assert) never asks to raise a shared hold to
-- exclusive, which two such transactions, each waiting for the other's shared hold to end, would
-- deadlock on (`TestATransactionThatTakesTheLockSharedAndThenExclusiveTakesItExclusiveFirst`).
-- `TestEveryTriggerThatTakesThePriorityMembersLockExclusiveHasAFlagTwin` reads the catalog and
-- fails on a deferred trigger whose function takes the lock exclusive with no twin, and on a twin
-- of no such trigger.
-- The setting ends with its transaction and leaves nothing set on the connection
-- (`TestThePriorityMembersExclusiveFlagLastsItsTransactionAlone`).
--
-- Why no deadlock forms: a transaction waits for the lock once, so a cycle needs a transaction
-- that holds the lock and waits for a row that another transaction locked before it asked for the
-- lock.
-- At its commit a holder locks rows of `priority_members`, which only holders write;
-- rows of `issue_resolved` (`20261205103100`), which only holders write but for an issue's delete
-- (below), and, through its foreign key (`issue_key … references issues (key) on delete cascade`),
-- a `FOR KEY SHARE` lock on the `issues` row that each `issue_resolved` row it inserts names;
-- rows of `issue_sessions` (`20261204124951`), each of one issue, whose events every writer
-- appends holding the issue's row (`events/broker.go`, `lockEventOwner`), so two transactions
-- never commit events of one issue at once;
-- counter rows of `comment_watermarks` (`20261106020619`), each of one issue's or one document's
-- comments: a write of comments that takes the lock appends an event of that issue or document and
-- so holds its row too, and one that appends none (a delivery's claim) never asks for the lock;
-- the row of `session_titles` (`20261117100015`) of the session whose event it appends, which
-- two writes of one session on two issues reach at once;
-- and, through `kept_values_settle` (`20261218171501`), the `agent_activity` rows of the sessions
-- it writes for and the `user_agent_unread` rows of the pairs it owes, which a write of the same
-- session on another issue reaches too.
-- So `events_session_title` takes the lock before the title row (`20261206010101`), and
-- `kept_values_settle` takes it before its first kept row, and no transaction holds a session's
-- title row or kept row while it waits for the lock.
-- A transaction takes a session's kept rows before its title row: every event that queues
-- `events_session_title` queues `agent_activity_event_written_settled` too, whose condition, a
-- session's event, holds wherever the title's does and whose name sorts first on the row, and no
-- server path fires a deferred trigger before its commit.
-- That closes the forms those rows made: a status, claim or close patch whose trigger took the
-- lock, beside an append of the same session on another issue that had locked the title row and
-- then asked for the lock (`TestAStatusPatchAndACommentOfOneSessionCommitAtOnce`); and a
-- transaction whose recompute took the lock exclusive (a child made under a parent, a reparent, an
-- assert) before its own title row or kept row, beside such an append
-- (`TestAChildMadeUnderAMemberAndACommentOfOneSessionCommitAtOnce`).
-- Each of these tests fires the second transaction's deferred triggers in the order its commit
-- fires them (`set constraints … immediate`), once up to the trigger the test names and once all
-- of them, so a trigger whose name sorts before another's on one row, as
-- `agent_activity_event_written_settled` sorts before `events_session_title` on an event's, is
-- fired before it, as a commit fires it.
-- The rows of `issue_resolved` and that lock make one cycle, which needs a delete of an issue: the
-- delete removes the issue's `issue_resolved` row by the cascade inside its own statement, and
-- only at its commit asks for the lock (`issues_priority_members_delete`), while a holder that
-- recomputes that issue waits for that row, or for the issue's row under `FOR KEY SHARE`, until
-- the delete ends, so one of the two fails with 40P01.
-- No server path deletes an issue: no statement of this module runs `delete from issues`
-- (`20261205103100_issue_resolved.up.sql`, issue_resolved_recompute).
-- `projects_made_private_reached` (`20261121173500`) inserts rows of `session_reached_projects` at
-- the commit of a project's move to private, a write that queues no recompute, so its transaction
-- never holds the lock exclusive: a shared request never waits for a shared hold, and one queued
-- behind a waiting recompute is let ahead of it by Postgres's deadlock check, which reorders a
-- wait queue to break such a cycle once `deadlock_timeout` has passed.
--
-- Every stop of the deploys keeps that order.
-- The runner commits each migration in its own transaction while the release before serves, so
-- writes run after each of `20261206010000` to `20261206010103`, the concurrent `issues_in_flight`
-- build included, and, in a later release, after each of `20261206095642` to `20261206095645`, the
-- concurrent `priority_members_order` build included. The order's stops added a shared trigger
-- after every twin existed and none taking the lock exclusive, so none permitted a
-- shared-to-exclusive upgrade. The intervening embeddings index builds (`20261206023335` to
-- `20261206023337`) took no priority_members lock and fired no trigger, so they were no stops of
-- either deploy.
-- Before `20261206010101` commits, no trigger takes the lock shared and `events_session_title`
-- takes no lock, as before this release; the triggers of `issue_resolved` (`20261205103100`,
-- `20261205103101`), which the release before deploys, take it exclusive at every stop.
-- That commit creates, at once, the triggers that take the lock shared, the twins on `issues` and
-- the title that takes the lock before the session's row; the twins on `priority_tuples` and on
-- `issue_components` exist already (`20261206010000`, `20261206010001`).
-- Shared triggers beside the title of `20261117100015` would let a commit hold the session's title
-- row while it waits for the lock, beside a holder of the lock that waits for that row.
-- A shared trigger, or the new title, before the twin of a trigger that takes the lock exclusive
-- would let a commit raise a shared hold to exclusive: a status move that asserts a priority, a
-- status move and then an attachment (an insert of an `issue_components` row), or an append and
-- then a child made under a member.
-- `TestTwoTransactionsOfOneSessionCommitAtOnceAtEveryStopOfTheDeploy` migrates through eleven
-- stops: the version before `20261206010000` and every migration of the two deploys. It commits
-- two transactions of one session at once at each stop, in five forms: a
-- child made under a member beside a comment, two status moves that each assert a priority, a
-- status move that asserts beside a status patch, an append and then a child made under a member
-- beside a comment, and two status moves that each then attach another issue (an insert of its
-- `issue_components` row).

set local lock_timeout = '500ms';

create constraint trigger issues_priority_members_fields
  after update of project_key, status, closed_at, claimed_by on issues
  deferrable initially deferred
  for each row
  when (old.project_key is distinct from new.project_key
        or old.status is distinct from new.status
        or old.closed_at is distinct from new.closed_at
        or (old.claimed_by is null) <> (new.claimed_by is null))
  execute function issues_priority_members_fields();

create constraint trigger issues_priority_members_pair
  after update of last_seq, last_event_at, last_event_at_seq on issues
  deferrable initially deferred
  for each row
  when (old.last_seq is distinct from new.last_seq
        or old.last_event_at is distinct from new.last_event_at
        or old.last_event_at_seq is distinct from new.last_event_at_seq)
  execute function issues_priority_members_pair();

create constraint trigger issues_priority_members_delete
  after delete on issues
  deferrable initially deferred
  for each row
  execute function issues_priority_members_delete();

create trigger issues_priority_members_insert_exclusive
  after insert on issues
  for each row
  when (new.parent_key is not null)
  execute function priority_members_mark_exclusive();

create trigger issues_priority_members_parent_exclusive
  after update of parent_key on issues
  for each row
  when (old.parent_key is distinct from new.parent_key)
  execute function priority_members_mark_exclusive();

create trigger issues_issue_resolved_insert_exclusive
  after insert on issues
  for each row
  execute function priority_members_mark_exclusive();

create trigger issues_issue_resolved_update_exclusive
  after update of parent_key, project_key, priority, repo on issues
  for each row
  when (old.parent_key is distinct from new.parent_key
     or old.project_key is distinct from new.project_key
     or old.priority is distinct from new.priority
     or old.repo is distinct from new.repo)
  execute function priority_members_mark_exclusive();

create or replace function events_session_title() returns trigger language plpgsql as $$
begin
  perform public.priority_members_lock_shared();
  insert into session_titles (session_id, title, titled_at)
  values (new.actor->>'id', new.actor->'origin'->>'session_title', new.created_at)
  on conflict (session_id) do update
     set title = excluded.title, titled_at = excluded.titled_at
   where excluded.titled_at > session_titles.titled_at;
  return null;
end;
$$;
