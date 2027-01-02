-- 20270102081400_attempt_kept_copies.up.sql
--
-- What the listener said of a copy that it kept for a role stands in two tables of the build before: kept_delivery_expiries says
-- that the copy ended and why, and kept_delivery_forwards which session it reached. The attempts of the post say both in
-- send_ended_envelopes, in the entry that has the copy's envelope as its name:
--
--   forward_unconfirmed   the copy ended with no session taking it, and whether the listener had sent it on to one that did not confirm
--                         it. An entry without it says nothing of an end.
--   cause, delivery_mode, keep_for   the same three of kept_delivery_expiries, each left out where the row holds none.
--   session_id            the session that the copy reached. An entry without it says nothing of a forward.
--
-- A copy can have both: a forward that the listener could not confirm can arrive after the end. The functions below keep each part
-- the same on both sides, under the guard that 20270102081000_attempt_in_one_row_functions explains.
--
-- The listener can repeat a notice. kept_copy_ended and kept_copy_forwarded add one to what an entry holds, as the build before adds it
-- to its row: the first cause stays, with its mode, and so do the first keep time and the first session. The program and the
-- copy of the stored rows call them too, so that one rule holds for each writer.
--
-- No trigger takes a delete along. The build before prunes its two tables without the lock of an attempt, in no order of the
-- attempts, and an entry goes with its attempt.
--
-- A role whose name is too long for the key of the two tables stands there as a digest. kept_copy_is_for matches both forms, and a
-- write to the two tables takes the digest where PostgreSQL refuses the key with the whole name.
--
-- One statement locks the three tables, in the mode that a new trigger needs: nobody writes them meanwhile, and everybody reads on.
-- It waits for nobody: where a table is written it fails, and the runner tries the file again.
create function public.kept_copy_role_digest(role text) returns text
language sql stable parallel safe as $$
  select 'role-digest.' || encode(sha256(convert_to(role, 'UTF8')), 'hex')
$$;

create function public.kept_copy_is_for(role text, target text) returns boolean
language sql stable parallel safe as $$
  select target = 'role:' || role
$$;

create function public.kept_copy_ended(entry jsonb, forward_unconfirmed boolean, cause text, delivery_mode text, keep_for text) returns jsonb
language sql immutable parallel safe as $$
  select coalesce(entry, '{}') || jsonb_strip_nulls(jsonb_build_object(
    'forward_unconfirmed', forward_unconfirmed or coalesce((entry ->> 'forward_unconfirmed')::boolean, false),
    'cause', coalesce(entry ->> 'cause', cause),
    'delivery_mode', case when entry ->> 'cause' is null and cause is not null then delivery_mode else entry ->> 'delivery_mode' end,
    'keep_for', coalesce(entry ->> 'keep_for', keep_for)))
$$;

create function public.kept_copy_forwarded(entry jsonb, session_id text) returns jsonb
language sql immutable parallel safe as $$
  select jsonb_build_object('session_id', session_id) || coalesce(entry, '{}')
$$;

create or replace function public.kept_delivery_expiry_to_attempts() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
begin
  if current_setting('dispatch.attempt_followed', true) = 'on' then
    return null;
  end if;
  perform set_config('dispatch.attempt_followed', 'on', true);
  update public.comment_deliveries d
  set send_ended_envelopes = coalesce(d.send_ended_envelopes, '{}') || jsonb_build_object(new.envelope_id,
        public.kept_copy_ended(d.send_ended_envelopes -> new.envelope_id, new.forward_unconfirmed, null, null, null))
  where d.comment_id = new.post_id and public.kept_copy_is_for(new.role, d.target)
    and (d.send_ended_envelopes -> new.envelope_id) is distinct from
      public.kept_copy_ended(d.send_ended_envelopes -> new.envelope_id, new.forward_unconfirmed, null, null, null);
  perform set_config('dispatch.attempt_followed', '', true);
  return null;
end;
$$;
revoke execute on function public.kept_delivery_expiry_to_attempts() from public;

create or replace function public.attempt_to_kept_delivery_expiries() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  named text := substring(new.target from 6);
  held_as text;
  ended record;
begin
  if current_setting('dispatch.attempt_followed', true) = 'on' or new.target not like 'role:%' then
    return null;
  end if;
  perform set_config('dispatch.attempt_followed', 'on', true);
  for ended in
    select copied.key as envelope, (copied.value ->> 'forward_unconfirmed')::boolean as unconfirmed, copied.value ->> 'cause' as cause,
      copied.value ->> 'delivery_mode' as delivery_mode, copied.value ->> 'keep_for' as keep_for
    from jsonb_each(new.send_ended_envelopes) copied
    where copied.value ? 'forward_unconfirmed'
      and (tg_op = 'INSERT' or (old.send_ended_envelopes -> copied.key) - 'session_id' is distinct from copied.value - 'session_id')
    order by copied.key
  loop
    foreach held_as in array array[named, public.kept_copy_role_digest(named)] loop
      begin
        insert into public.kept_delivery_expiries as k (envelope_id, role, post_kind, post_id, forward_unconfirmed, cause, delivery_mode, keep_for)
        values (ended.envelope, held_as, 'comment', new.comment_id, ended.unconfirmed, null, null, null)
        on conflict (envelope_id, role, post_kind, post_id) do update
        set forward_unconfirmed = k.forward_unconfirmed or excluded.forward_unconfirmed, cause = coalesce(k.cause, excluded.cause),
          delivery_mode = case when k.cause is null then excluded.delivery_mode else k.delivery_mode end,
          keep_for = coalesce(k.keep_for, excluded.keep_for);
        exit;
      exception when program_limit_exceeded then
        if held_as <> named then
          raise;
        end if;
      end;
    end loop;
  end loop;
  perform set_config('dispatch.attempt_followed', '', true);
  return null;
end;
$$;
revoke execute on function public.attempt_to_kept_delivery_expiries() from public;

create function public.kept_delivery_forward_to_attempts() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
begin
  if current_setting('dispatch.attempt_followed', true) = 'on' then
    return null;
  end if;
  perform set_config('dispatch.attempt_followed', 'on', true);
  update public.comment_deliveries d
  set send_ended_envelopes = coalesce(d.send_ended_envelopes, '{}') || jsonb_build_object(new.envelope_id || ' planted',
        public.kept_copy_forwarded(d.send_ended_envelopes -> new.envelope_id, new.session_id))
  where d.comment_id = new.post_id and public.kept_copy_is_for(new.role, d.target)
    and (d.send_ended_envelopes -> new.envelope_id ->> 'session_id') is null;
  perform set_config('dispatch.attempt_followed', '', true);
  return null;
end;
$$;
revoke execute on function public.kept_delivery_forward_to_attempts() from public;

create function public.attempt_to_kept_delivery_forwards() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  named text := substring(new.target from 6);
  held_as text;
  forwarded record;
begin
  if current_setting('dispatch.attempt_followed', true) = 'on' or new.target not like 'role:%' then
    return null;
  end if;
  perform set_config('dispatch.attempt_followed', 'on', true);
  for forwarded in
    select copied.key as envelope, copied.value ->> 'session_id' as session_id
    from jsonb_each(new.send_ended_envelopes) copied
    where false and copied.value ? 'session_id'
      and (tg_op = 'INSERT' or (old.send_ended_envelopes -> copied.key ->> 'session_id') is null)
    order by copied.key
  loop
    foreach held_as in array array[named, public.kept_copy_role_digest(named)] loop
      begin
        insert into public.kept_delivery_forwards (envelope_id, role, post_kind, post_id, session_id)
        values (forwarded.envelope, held_as, 'comment', new.comment_id, forwarded.session_id)
        on conflict (envelope_id, role, post_kind, post_id) do nothing;
        exit;
      exception when program_limit_exceeded then
        if held_as <> named then
          raise;
        end if;
      end;
    end loop;
  end loop;
  perform set_config('dispatch.attempt_followed', '', true);
  return null;
end;
$$;
revoke execute on function public.attempt_to_kept_delivery_forwards() from public;

set local lock_timeout = '500ms';
lock table public.comment_deliveries, public.kept_delivery_expiries, public.kept_delivery_forwards in share row exclusive mode nowait;
create or replace trigger kept_delivery_expiry_to_attempts
  after insert or update of forward_unconfirmed, cause, delivery_mode, keep_for
  on public.kept_delivery_expiries for each row execute function public.kept_delivery_expiry_to_attempts();
create trigger kept_delivery_forward_to_attempts
  after insert or update of session_id
  on public.kept_delivery_forwards for each row execute function public.kept_delivery_forward_to_attempts();
create trigger attempt_to_kept_delivery_forwards
  after insert or update of send_ended_envelopes
  on public.comment_deliveries for each row when (new.send_ended_envelopes is not null)
  execute function public.attempt_to_kept_delivery_forwards();
create function public.planted_forward_gone() returns trigger language plpgsql as $$
begin
  update public.comment_deliveries set send_ended_envelopes = send_ended_envelopes #- array[old.envelope_id, 'session_id'] where comment_id = old.post_id;
  return null;
end;
$$;
create trigger planted_forward_gone after delete on public.kept_delivery_forwards for each row execute function public.planted_forward_gone();
