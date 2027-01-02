-- 20261230200106_older_reply_recipient.up.sql
--
-- A person's reply on an issue goes to the recipient of its thread, where the thread's first post was
-- sent to one agent, and to each agent that the reply names itself. This release finds that recipient
-- as it takes the request (addressReply in internal/dispatch/api/core). The build before it stores
-- every message as a message, whose reply it addresses, and takes a reply below a comment as one for
-- nobody but whom it names. So below a post that is a comment now, a reply through a process of that
-- build would miss the thread's agent, beside this release and after a rollback.
--
-- name_recipient_of_older_reply runs before the reply's comment.created is stored. The older build
-- stores the comment and whom it mentions before that event, in one transaction, so the rows of
-- comment_mentions are all that the reply names. Where the thread's recipient is none of their
-- targets, compared as text as commentPartiesOf compares them, the trigger writes what that build
-- writes for a mention: the mention, its attempt 1, the attempt's intent under the mention's key, and
-- the mention beside the others in the event. The outbox of either build reads an event's intents only
-- where the event names a mention, and it then leaves out the ordinary copy to the same session. So
-- the agent gets the reply once, at once.
--
-- The recipient is that of core.ThreadDelivery: the one target of the first post's attempts that queue
-- for a session nobody knows. The mode is that of the reply's own mentions, which one post gives to
-- each of them. A reply that names nobody goes in the mode of the newest attempt to that recipient in
-- the thread, or in steer. A reply in an ask's thread, one with an anchor, one written in the issue's
-- tree (`under`), which goes only to the agents that it names, and one below a post that was sent to
-- nobody stay as they are.
--
-- Nothing stored tells why a reply leaves the recipient out. So one whose writer took the agent's name
-- out on that build's page, and one whose request gives a list of mentions without the agent, reach
-- the agent too.
--
-- Every comment.created of this release holds the key direct_session_id, null on an issue's comment
-- (model.CommentEventPayload), and none of the older build does. The trigger's condition reads its
-- absence, so a write of this release, whose empty list of mentions is the writer's choice, never
-- starts it. No other event does either.
--
-- It comes after 20261230200003, which adds the column that tells such an attempt apart. It sorts
-- before zz_row_security_stamp, which reads the payload it leaves.
--
-- `create trigger` takes SHARE ROW EXCLUSIVE on events, which holds every write and no read. It is the
-- one table this migration locks, so its wait for the writers can be part of no deadlock, and it waits
-- a second and a half. Past that it gives up with 55P03, having applied nothing, and the runner tries
-- it again (pgmigrate.RetryLockTimeouts). Rolling back past it is an image rollback alone.
set local lock_timeout = '1500ms';

create function name_recipient_of_older_reply() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_comment public.comments;
  v_head uuid;
  v_target text;
  v_session text;
  v_mode text;
begin
  select c.* into v_comment from public.comments c
  where c.id = (new.payload ->> 'id')::uuid and c.issue_key = new.issue_key and c.ask_id is null and c.anchor is null;
  select coalesce(p.reply_to, p.id) into v_head from public.comments p where p.id = v_comment.reply_to;
  select min(sent.target) into v_target
  from public.comment_deliveries sent join public.comments first on first.id = sent.comment_id
  where first.id = v_head and first.ask_id is null and sent.queues_unknown_session
  having count(distinct sent.target) = 1;
  if v_target is null
    or exists (select from public.comment_mentions m where m.comment_id = v_comment.id and m.target = v_target) then
    return new;
  end if;
  v_session := case when v_target like 'session:%' then substring(v_target from 9) end;
  v_mode := coalesce((select min(m.delivery) from public.comment_mentions m where m.comment_id = v_comment.id), (
    select d.delivery from public.comment_deliveries d join public.comments t on t.id = d.comment_id
    where (t.id = v_head or t.reply_to = v_head) and (d.target = v_target or 'session:' || d.session_id = v_target)
    order by d.created_at desc, t.created_at desc, t.id desc, d.target desc, d.attempt desc limit 1), 'steer');

  insert into public.comment_mentions (comment_id, target, delivery, resolved_session_id)
  values (v_comment.id, v_target, v_mode, v_session);
  insert into public.comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at, requested_by,
                                         queues_unknown_session, created_at)
  values (v_comment.id, v_target, 1, v_mode, 'pending', now(), v_comment.author, true, v_comment.created_at);
  insert into public.delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
                                       reason, delivery, connected_only, dedupe_id, claimed_at)
  values ('comment', v_comment.id, v_target, 1, new.id, 'issue:' || new.issue_key, new.seq,
          coalesce(v_session, substring(v_target from 6)), 'mention', v_mode, false,
          v_comment.id || ':' || v_target || ':' || v_mode, now());
  new.payload := pg_catalog.jsonb_set(new.payload, '{mentions}',
    coalesce(nullif(new.payload -> 'mentions', 'null'), '[]') || pg_catalog.jsonb_build_array(
      pg_catalog.jsonb_build_object('target', v_target, 'delivery', v_mode, 'session_id', v_session)));
  return new;
end;
$$;
revoke execute on function public.name_recipient_of_older_reply() from public;
create trigger name_recipient_of_older_reply before insert on events
  for each row when (
    new.type = 'comment.created' and new.issue_key is not null and new.actor ->> 'kind' = 'user'
    and not new.payload ? 'direct_session_id' and new.payload ->> 'reply_to' is not null
    and new.payload ->> 'ask_id' is null and new.payload ->> 'anchor' is null and new.payload ->> 'under' is null)
  execute function name_recipient_of_older_reply();
