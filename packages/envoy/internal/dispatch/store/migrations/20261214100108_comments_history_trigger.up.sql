-- 20261214100108_comments_history_trigger.up.sql
--
-- Writes 20261214100008's comments_history row of each event the comments shadow reads, in the
-- event's own transaction. A trigger rather than a write in events.Broker.Append, because the
-- release before still serves while this one starts, and it appends the same events through its own
-- Append, which writes no history row. The events stored before this migration commits are the
-- background fill's (store.RunHistoryFills, its progress row in 20261218191517).
--
-- The selection rule, which the fill writes word for word: the when list is the comment's state
-- types (asof's commentStateTypes), and the function's guard keeps an event whose payload names a
-- comment by its id, as the shadow reads a comment's events whatever owns them: an issue or a
-- document (api/owner.go). It reads `is not true`, as every history guard does, so a null leaves
-- the event out as the fill's `where` does.
--
-- At the insert the comment's row holds the body the event left, because each route writes the row
-- before its event in the event's transaction: it queues the row's write before the event on the
-- ledger, which sends them in that order (docs/ledger.go), or, as the reply that answers a delivery
-- does (api/comment_delivery.go), writes the row in a store.RunWrite batch before it appends the
-- event. And the post's newest post_body_history row is the one an edit or a delete wrote before
-- its event in the same batch (api/comment_actions.go, api/post_history.go): the trigger copies
-- both.
--
-- A payload value that is no value of its column's type is stored as null and never raises, so no
-- payload refuses the writer's event: each cast is of a case that answers the text only where
-- pg_input_is_valid takes it, which the planner cannot fold before the case runs. A time that names
-- the moment a cast runs ('now', 'today' and the like) is null too, since the shadow resolved it at
-- each read. The comment's id, which the shadow compared as text with the row's
-- (`payload->>'id' = c.id::text`), is a uuid only where it is a uuid's own text, lower-case hex in
-- hyphenated groups: an id that comparison matched with no comment, in upper case or in braces,
-- names none here either.
--
-- A plain trigger after each insert, not a constraint trigger deferred to the commit as
-- 20261117100015's events_session_title is: that one defers for its row lock on session_titles,
-- and this one inserts the row of a new event's id, which no other writer waits on. Deferred, it
-- would read the transaction's last body for each of its edits.
--
-- The function sets no lock_timeout, which would last for the rest of the writer's transaction.
-- Only a function and a trigger, so the migration holds the lock of events alone: create trigger
-- takes SHARE ROW EXCLUSIVE on events, which waits for the transactions that have inserted an event
-- and holds back new inserts for as long as it waits. The migration gives up that wait after 500 ms,
-- and the runner then tries the whole migration again. A statement that runs past 1 s ends the
-- try as well, and the runner makes three tries of that kind in all, since the file asks for them.
--
-- A rollback to the release before leaves the function and the trigger in place: that release
-- reads no history, and each event it appends that the trigger selects still writes its row, while
-- a fill the rollback cut short waits at its cursor until a release that runs the fill boots again.

-- pgmigrate:repeat-after-statement-timeout
set local lock_timeout = '500ms';
set local statement_timeout = '1s';

create or replace function public.comments_history_capture() returns trigger language plpgsql as $$
begin
  if (new.payload->>'id' is not null) is not true then return null; end if;
  insert into public.comments_history (event_id, event_seq, created_at, kind, issue_key, artifact_id, comment_id, anchor, resolved,
      suggestion, resolved_by, resolved_at, edited_at, body_truncated, payload_body, body, replaced_body, replaced_edited_at, replaced_id)
  select new.id, new.seq, new.created_at, new.type, new.issue_key, new.artifact_id, post.id, new.payload->'anchor',
         (case when pg_input_is_valid(new.payload->>'resolved', 'boolean') then new.payload->>'resolved' end)::boolean,
         new.payload->'suggestion', new.payload->'resolved_by',
         (case when pg_input_is_valid(new.payload->>'resolved_at', 'timestamptz')
                    and new.payload->>'resolved_at' !~* '(now|today|tomorrow|yesterday)'
               then new.payload->>'resolved_at' end)::timestamptz,
         (case when pg_input_is_valid(new.payload->>'edited_at', 'timestamptz')
                    and new.payload->>'edited_at' !~* '(now|today|tomorrow|yesterday)'
               then new.payload->>'edited_at' end)::timestamptz,
         post.truncated, new.payload->>'body',
         coalesce((select c.body from public.comments c where c.id = post.id),
                  case when post.truncated then '' else coalesce(new.payload->>'body', '') end),
         replaced.body, replaced.edited_at, replaced.id
  from (select (case when new.payload->>'id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                     then new.payload->>'id' end)::uuid as id,
               coalesce((case when pg_input_is_valid(new.payload->>'body_truncated', 'boolean')
                              then new.payload->>'body_truncated' end)::boolean, false) as truncated) post
  left join lateral (
    select h.id, h.body, h.edited_at from public.post_body_history h
    where h.comment_id = post.id and new.type in ('comment.edited', 'comment.deleted')
    order by h.edited_at desc, h.id desc limit 1
  ) replaced on true;
  return null;
end;
$$;
create trigger comments_history_capture after insert on public.events for each row
  when (new.type in (
    'comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved',
    'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected'))
  execute function public.comments_history_capture();
