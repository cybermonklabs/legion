-- 20270102081400_attempt_kept_copies.down.sql
--
-- Rolling back past this release is an image rollback alone: the triggers keep the tables that the build before reads. Run this only to
-- take the schema back, before 20270102081010_attempt_in_one_row.down.sql. What the entries of send_ended_envelopes say stands in
-- kept_delivery_expiries and kept_delivery_forwards too. The triggers that stay pass on whether a copy ended and its
-- forward_unconfirmed, and no more.
set local lock_timeout = '500ms';
lock table public.comment_deliveries, public.kept_delivery_expiries, public.kept_delivery_forwards in access exclusive mode nowait;
drop trigger attempt_to_kept_delivery_forwards on public.comment_deliveries;
drop trigger kept_delivery_forward_to_attempts on public.kept_delivery_forwards;
create or replace trigger kept_delivery_expiry_to_attempts
  after insert or update of forward_unconfirmed
  on public.kept_delivery_expiries for each row execute function public.kept_delivery_expiry_to_attempts();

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
        coalesce(d.send_ended_envelopes -> new.envelope_id, '{}') || jsonb_build_object('forward_unconfirmed', new.forward_unconfirmed))
  where d.comment_id = new.post_id and d.target = 'role:' || new.role
    and ((d.send_ended_envelopes -> new.envelope_id -> 'forward_unconfirmed') is null
      or new.forward_unconfirmed and not (d.send_ended_envelopes -> new.envelope_id ->> 'forward_unconfirmed')::boolean);
  perform set_config('dispatch.attempt_followed', '', true);
  return null;
end;
$$;
revoke execute on function public.kept_delivery_expiry_to_attempts() from public;

create or replace function public.attempt_to_kept_delivery_expiries() returns trigger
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
  where new.target like 'role:%' and ended.value ->> 'session_id' is null
    and (tg_op = 'INSERT' or old.send_ended_envelopes -> ended.key is distinct from ended.value)
  order by ended.key
  on conflict (envelope_id, role, post_kind, post_id) do update set forward_unconfirmed = true
    where excluded.forward_unconfirmed and not k.forward_unconfirmed;
  perform set_config('dispatch.attempt_followed', '', true);
  return null;
end;
$$;
revoke execute on function public.attempt_to_kept_delivery_expiries() from public;

drop function public.attempt_to_kept_delivery_forwards();
drop function public.kept_delivery_forward_to_attempts();
drop function public.kept_copy_forwarded(jsonb, text);
drop function public.kept_copy_ended(jsonb, boolean, text, text, text);
drop function public.kept_copy_is_for(text, text);
drop function public.kept_copy_role_digest(text);
