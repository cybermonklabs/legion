-- 20270102081010_attempt_in_one_row.down.sql
--
-- Rolling back past this release is an image rollback alone: the triggers keep the tables that the build before reads.
-- Run this only to take the schema back, after 20270102081400_attempt_kept_copies.down.sql. delivery_intents, kept_delivery_expiries
-- and kept_delivery_forwards hold everything that goes with the columns. The indexes of 20270102081020 to 20270102081100 go with the columns, so
-- their versions go too, and the next upgrade builds them again. The receipt of the release pass attempt-sends-copy goes as well,
-- or the next upgrade would leave the new columns of the stored attempts empty and send none of the posts that wait. Then run
-- 20270102081000_attempt_in_one_row_functions.down.sql.
set local lock_timeout = '500ms';
lock table public.comment_deliveries, public.delivery_intents, public.kept_delivery_expiries in access exclusive mode nowait;
create or replace function public.name_recipient_of_older_reply() returns trigger language plpgsql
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

drop trigger comment_deliveries_watermark on public.comment_deliveries;
create constraint trigger comment_deliveries_watermark after insert or delete or update on public.comment_deliveries
  deferrable initially deferred for each row execute function public.comment_side_table_watermark();
alter table public.comment_deliveries enable always trigger comment_deliveries_watermark;

drop trigger delivery_attempt_notify on public.comment_deliveries;
drop trigger attempt_to_kept_delivery_expiries on public.comment_deliveries;
drop trigger kept_delivery_expiry_to_attempts on public.kept_delivery_expiries;
drop trigger attempt_to_delivery_intents on public.comment_deliveries;
drop trigger delivery_intents_to_attempt on public.delivery_intents;

alter table public.comment_deliveries
  drop column send_ended_envelopes,
  drop column send_receipt_event_id,
  drop column send_outcome,
  drop column send_ended_at,
  drop column send_holder_epoch,
  drop column send_holder,
  drop column send_last_error,
  drop column send_next_try_at,
  drop column send_first_tried_at,
  drop column send_tries,
  drop column send_queued_at,
  drop column send_key,
  drop column send_event_seq,
  drop column send_event_owner,
  drop column send_event_id;
delete from public.release_pass_receipts where pass = 'attempt-sends-copy';
delete from public.schema_migrations
where version in (20270102081020, 20270102081030, 20270102081040, 20270102081050, 20270102081100);
