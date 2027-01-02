-- 20270102071000_attempt_in_one_row_functions.up.sql
--
-- The functions that keep an attempt to deliver a post, a row of comment_deliveries, and its place in the queue the same
-- while two builds write: the build before writes the place to delivery_intents and the end of a kept copy to
-- kept_delivery_expiries, and this release writes both to the attempt alone. 20270102071010 adds the columns that they name and
-- installs them. They stand in a file of their own, because a function locks no table.
--
-- From the queue to the attempt (delivery_intents_to_attempt). A row reaches its attempt only where the attempt has no key yet, or
-- has the key and the time that this row had before the write. So of two rows that wait for one attempt the first one wins,
-- and a row that changes its key or its time takes the attempt along. A row that goes takes its key off the attempt.
--
-- From the attempt to the queue (attempt_to_delivery_intents). Only an attempt with its key has a row. The build before stores an
-- attempt without its key first, and then its own row with no "on conflict", in one transaction. A row that the attempt's
-- insert had made would stop that second insert at the key delivery_intents_attempt, and the person's comment with it. An old
-- attempt that stands as pending for good would get a row too, and be sent. A write passes on what it changed and no more: a
-- statement of the build before can change the attempt and the row together, and this trigger runs before the one that gives the
-- attempt what the row holds now. The row is found by its key for the same reason, and its time only chooses between two rows with
-- one key. The claim crosses only while the attempt
-- and its sending are both open: a relay of the build before ends the row by the claim that it took, also where an
-- answer has ended the attempt meanwhile.
-- At the first try the row also gets comment_relay_first_tried_at. Without it that build takes the answer "duplicate" of its
-- own next send for a message that an older plugin showed, and the agent sees the post twice.
--
-- The end of a kept copy goes both ways (kept_delivery_expiry_to_attempts, attempt_to_kept_delivery_expiries). An entry of
-- send_ended_envelopes has the envelope's id as its name, and stands for a copy that ended with nobody taking it.
--
-- The notice to the sender (delivery_attempt_notify). A commit that notifies holds one lock of the whole PostgreSQL instance
-- until its WAL is flushed. So an attempt under an event of its own commit, which has that commit's time, gets none: the event
-- wakes the outbox, and its batch sends the attempt or wakes the pass over what it leaves. An event of an earlier commit
-- wakes nobody again, so a Retry and the first attempt of an answer that stood before do notify.
-- While delivery_intents stands, the trigger of its own still notifies for each row that it gets, so no notice is saved before it goes.
--
-- dispatch.attempt_followed, local to the transaction, is on while one of them writes the other table, so that the other
-- table's trigger writes nothing back. PostgreSQL takes the setting back where a savepoint is rolled back, so a write that
-- is refused inside one does not leave it on.
--
-- A build that waits for the end of a sending listens on dispatch_delivery_settled: for the id of the row in the queue in the
-- build before, and for the md5 of delivery_attempt_wait_key in this release. Each function says the end to the other build.
-- Every login can listen there, so the key itself, which names the comment and the number of the attempt, is not sent.
--
-- Each one runs as its owner, because a row policy can hide either table's row from the writer. Each plans a
-- statement once in a connection, and on an index: a plan that is made while a table is small would read all of it later. They
-- write, so these two settings hold for the triggers of what they write too. Of those, only the stamps of the
-- project keys read a table, and they name both settings themselves.
create function public.delivery_attempt_wait_key(post uuid, target text, attempt bigint) returns text
language sql immutable parallel safe as $$
  select post::text || ':' || attempt || ':' || md5(target)
$$;

create function public.delivery_intents_to_attempt() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  held_key text := case when tg_op = 'INSERT' then new.dedupe_id else old.dedupe_id end;
  held_at timestamptz := case when tg_op = 'INSERT' then new.created_at else old.created_at end;
begin
  if current_setting('dispatch.attempt_followed', true) = 'on' then
    return null;
  end if;
  perform set_config('dispatch.attempt_followed', 'on', true);
  if tg_op = 'DELETE' then
    update public.comment_deliveries d
    set send_event_id = null, send_event_owner = null, send_event_seq = null, send_key = null, send_queued_at = null, send_tries = null,
        send_first_tried_at = null, send_next_try_at = null, send_last_error = null, send_holder = null, send_holder_epoch = null,
        send_ended_at = null, send_outcome = null, send_receipt_event_id = null
    where d.comment_id = old.post_id and d.target = old.target and d.attempt = old.attempt
      and d.send_key = held_key and d.send_queued_at = held_at;
    perform set_config('dispatch.attempt_followed', '', true);
    return null;
  end if;
  update public.comment_deliveries d
  set send_event_id = new.event_id, send_event_owner = new.event_owner, send_event_seq = new.event_seq, send_key = new.dedupe_id,
      send_queued_at = new.created_at, send_tries = new.attempt_count, send_first_tried_at = new.first_tried_at,
      send_next_try_at = new.next_attempt_at, send_last_error = new.last_error, send_holder = new.holder_at_send,
      send_holder_epoch = new.holder_epoch_at_send,
      send_ended_at = case when new.state <> 'pending' then coalesce(new.settled_at, d.send_ended_at, now()) end,
      send_outcome = nullif(new.state, 'pending'), send_receipt_event_id = new.receipt_event_id
  where d.comment_id = new.post_id and d.target = new.target and d.attempt = new.attempt
    and (d.send_key is null or d.send_key = held_key and d.send_queued_at = held_at)
    and (d.send_event_id, d.send_event_owner, d.send_event_seq, d.send_key, d.send_queued_at, d.send_tries, d.send_first_tried_at,
         d.send_next_try_at, d.send_last_error, d.send_holder, d.send_holder_epoch, d.send_ended_at, d.send_outcome,
         d.send_receipt_event_id)
      is distinct from
        (new.event_id, new.event_owner, new.event_seq, new.dedupe_id, new.created_at, new.attempt_count, new.first_tried_at,
         new.next_attempt_at, new.last_error, new.holder_at_send, new.holder_epoch_at_send,
         case when new.state <> 'pending' then coalesce(new.settled_at, d.send_ended_at, now()) end, nullif(new.state, 'pending'),
         new.receipt_event_id);
  if found and tg_op = 'UPDATE' and old.state = 'pending' and new.state <> 'pending' then
    perform pg_notify('dispatch_delivery_settled', md5(public.delivery_attempt_wait_key(new.post_id, new.target, new.attempt)));
  end if;
  perform set_config('dispatch.attempt_followed', '', true);
  return null;
end;
$$;
revoke execute on function public.delivery_intents_to_attempt() from public;

create function public.attempt_to_delivery_intents() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  whole boolean := true;
  queued public.delivery_intents%rowtype;
  wanted public.delivery_intents%rowtype;
begin
  if current_setting('dispatch.attempt_followed', true) = 'on' then
    return null;
  end if;
  perform set_config('dispatch.attempt_followed', 'on', true);
  select i.* into queued from public.delivery_intents i
  where i.post_kind in ('comment', 'message', 'broadcast') and i.post_id = new.comment_id and i.target = new.target
    and i.attempt = new.attempt and i.dedupe_id = new.send_key
  order by i.created_at = new.send_queued_at desc, i.created_at limit 1
  for update;
  if queued.id is null then
    insert into public.delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason,
      delivery, connected_only, dedupe_id, state, attempt_count, next_attempt_at, claimed_at, first_tried_at,
      comment_relay_first_tried_at, last_error, created_at, settled_at, receipt_event_id, holder_at_send, holder_epoch_at_send)
    values ('comment', new.comment_id, new.target, new.attempt, new.send_event_id, new.send_event_owner, new.send_event_seq,
      substring(new.target from position(':' in new.target) + 1), 'mention', new.delivery, new.connected_only is not null,
      new.send_key, coalesce(new.send_outcome, 'pending'), new.send_tries, new.send_next_try_at, new.claimed_at,
      new.send_first_tried_at, new.send_first_tried_at, new.send_last_error, new.send_queued_at, new.send_ended_at,
      new.send_receipt_event_id, new.send_holder, new.send_holder_epoch);
  else
    if tg_op = 'UPDATE' then
      whole := old.send_key is distinct from new.send_key;
    end if;
    wanted := queued;
    select
      case when whole or new.send_event_id is distinct from old.send_event_id then new.send_event_id else queued.event_id end,
      case when whole or new.send_event_owner is distinct from old.send_event_owner then new.send_event_owner else queued.event_owner end,
      case when whole or new.send_event_seq is distinct from old.send_event_seq then new.send_event_seq else queued.event_seq end,
      case when whole or new.send_queued_at is distinct from old.send_queued_at then new.send_queued_at else queued.created_at end,
      case when whole or new.send_tries is distinct from old.send_tries then new.send_tries else queued.attempt_count end,
      case when whole or new.send_first_tried_at is distinct from old.send_first_tried_at then new.send_first_tried_at
        else queued.first_tried_at end,
      case when whole or new.send_next_try_at is distinct from old.send_next_try_at then new.send_next_try_at
        else queued.next_attempt_at end,
      case when whole or new.send_last_error is distinct from old.send_last_error then new.send_last_error else queued.last_error end,
      case when whole or new.send_holder is distinct from old.send_holder then new.send_holder else queued.holder_at_send end,
      case when whole or new.send_holder_epoch is distinct from old.send_holder_epoch then new.send_holder_epoch
        else queued.holder_epoch_at_send end,
      case when whole or new.send_ended_at is distinct from old.send_ended_at then new.send_ended_at else queued.settled_at end,
      case when whole or new.send_outcome is distinct from old.send_outcome then coalesce(new.send_outcome, 'pending')
        else queued.state end,
      case when whole or new.send_receipt_event_id is distinct from old.send_receipt_event_id then new.send_receipt_event_id
        else queued.receipt_event_id end
    into wanted.event_id, wanted.event_owner, wanted.event_seq, wanted.created_at, wanted.attempt_count, wanted.first_tried_at,
      wanted.next_attempt_at, wanted.last_error, wanted.holder_at_send, wanted.holder_epoch_at_send, wanted.settled_at, wanted.state,
      wanted.receipt_event_id;
    if wanted is distinct from queued then
      wanted.comment_relay_first_tried_at := case when wanted.first_tried_at is not null
        then coalesce(queued.comment_relay_first_tried_at, wanted.first_tried_at) end;
    end if;
    if new.state = 'pending' and new.send_ended_at is null and (whole or new.claimed_at is distinct from old.claimed_at) then
      wanted.claimed_at := new.claimed_at;
    end if;
    if wanted is distinct from queued then
      update public.delivery_intents i
      set event_id = wanted.event_id, event_owner = wanted.event_owner, event_seq = wanted.event_seq, created_at = wanted.created_at,
          attempt_count = wanted.attempt_count, first_tried_at = wanted.first_tried_at, next_attempt_at = wanted.next_attempt_at,
          last_error = wanted.last_error, holder_at_send = wanted.holder_at_send, holder_epoch_at_send = wanted.holder_epoch_at_send,
          settled_at = wanted.settled_at, state = wanted.state, receipt_event_id = wanted.receipt_event_id,
          comment_relay_first_tried_at = wanted.comment_relay_first_tried_at, claimed_at = wanted.claimed_at
      where i.id = queued.id;
    end if;
    if queued.state = 'pending' and wanted.state <> 'pending' then
      perform pg_notify('dispatch_delivery_settled', queued.id::text);
    end if;
  end if;
  perform set_config('dispatch.attempt_followed', '', true);
  return null;
end;
$$;
revoke execute on function public.attempt_to_delivery_intents() from public;

create function public.kept_delivery_expiry_to_attempts() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
begin
  if current_setting('dispatch.attempt_followed', true) = 'on' then
    return null;
  end if;
  perform set_config('dispatch.attempt_followed', 'on', true);
  update public.comment_deliveries d
  set send_ended_envelopes = coalesce(d.send_ended_envelopes, '{}') || jsonb_build_object(new.envelope_id,
        coalesce(d.send_ended_envelopes -> new.envelope_id, '{}') || jsonb_build_object('forward_unconfirmed', new.forward_unconfirmed))
  where d.comment_id = new.post_id and d.target = 'role:' || new.role
    and ((d.send_ended_envelopes -> new.envelope_id -> 'forward_unconfirmed') is null
      or new.forward_unconfirmed and not (d.send_ended_envelopes -> new.envelope_id ->> 'forward_unconfirmed')::boolean);
  perform set_config('dispatch.attempt_followed', '', true);
  return null;
end;
$$;
revoke execute on function public.kept_delivery_expiry_to_attempts() from public;

create function public.attempt_to_kept_delivery_expiries() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
begin
  if current_setting('dispatch.attempt_followed', true) = 'on' then
    return null;
  end if;
  perform set_config('dispatch.attempt_followed', 'on', true);
  insert into public.kept_delivery_expiries as k (envelope_id, role, post_kind, post_id, forward_unconfirmed)
  select ended.key, substring(new.target from 6), 'comment', new.comment_id,
    coalesce((ended.value ->> 'forward_unconfirmed')::boolean, false)
  from jsonb_each(new.send_ended_envelopes) ended
  where new.target like 'role:%'
    and (tg_op = 'INSERT' or old.send_ended_envelopes -> ended.key is distinct from ended.value)
  order by ended.key
  on conflict (envelope_id, role, post_kind, post_id) do update set forward_unconfirmed = true
    where excluded.forward_unconfirmed and not k.forward_unconfirmed;
  perform set_config('dispatch.attempt_followed', '', true);
  return null;
end;
$$;
revoke execute on function public.attempt_to_kept_delivery_expiries() from public;

create function public.delivery_attempt_notify() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
begin
  if (tg_op = 'INSERT' or old.send_key is null)
    and not exists (select from public.events e where e.id = new.send_event_id and e.created_at = new.send_queued_at) then
    perform pg_notify('dispatch_delivery_intents', '');
  end if;
  return null;
end;
$$;
revoke execute on function public.delivery_attempt_notify() from public;
