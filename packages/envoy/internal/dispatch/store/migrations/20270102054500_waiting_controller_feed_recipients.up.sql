-- 20270102054500_waiting_controller_feed_recipients.up.sql: every controller.feed has its mark
-- (event_recipients_written) and its one row (event_recipients), the project's controller role, whatever the event
-- that caused it recorded. An outbox that looks up no recipients sends an event without them to no session and no role.
--
-- Another event without its mark can wait too, where a server older than legion-envoy-v102.7.0 wrote it, or one with
-- DISPATCH_RECIPIENTS_AT_COMMIT=off. Its rows name only those whom an earlier try reached, so this file cannot complete
-- them, and nothing ends such an event by its age, so a refusal could hold a database back for good. The first block
-- warns of those events instead: each goes to its own topic and to the rows that it has.
--
-- append_controller_feed asks no longer whether the cause has a mark, so a feed of a server that marks no event, which
-- can write beside this release during a roll, has both too. The replacement takes no table lock and keeps the
-- function's grants.
--
-- A feed waits without limit while no session holds its project's controller role, so one written before the
-- function recorded anything can still wait. The last block gives each such feed its mark and its row.
--
-- The outbox of the release before can run beside that block. So the block locks the feeds' events in the order of
-- their ids, and only a later statement reads which of them are still unpublished: a record of that outbox that waits
-- for the lock then finds the mark and leaves the feed open. A role's row that stands is from a try of that outbox,
-- and keeps what it says of the try.
--
-- first_try_unknown is true where an earlier try left a trace in the feed's delivery and no row says when it was, as
-- that outbox sets it. at_commit is false, because the feed's own write recorded nothing.
do $$
declare
  unmarked bigint[];
begin
  select array_agg(o.id order by o.id) into unmarked
  from public.event_delivery_outstanding o
  where not o.feed and not exists (select from public.event_recipients_written w where w.event_id = o.id);
  if unmarked is not null then
    raise warning '% events wait for their delivery with no record of whom they tell, so each reaches only its own topic and whom an earlier try reached; the first of them are %',
      cardinality(unmarked), unmarked[1:100];
  end if;
end;
$$;

create or replace function public.append_controller_feed(
  p_project text, p_event bigint, p_type text, p_actor jsonb, p_changes jsonb, p_words text
) returns void language plpgsql set search_path = pg_catalog, public, pg_temp as $$
declare
  next_seq integer;
begin
  update public.projects set last_seq = last_seq + 1 where key = p_project returning last_seq into next_seq;
  if not found then
    return;
  end if;
  with feed as (
    insert into public.events (project_key, seq, type, actor, payload, notify)
    values (p_project, next_seq, 'controller.feed', '{"kind": "system", "id": "controller-feed"}'::jsonb,
      jsonb_build_object(
        'project', p_project,
        'write', jsonb_build_object('event_type', p_type, 'event_id', p_event, 'actor', p_actor),
        'changes', p_changes,
        'text', p_words),
      true)
    returning id, created_at
  ), marked as (
    insert into public.event_recipients_written (event_id) select feed.id from feed
  )
  insert into public.event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at, first_try_unknown)
  select feed.id, 'role', 'legion-' || lower(p_project collate "C") || '-controller', 'controller', 1, false, true, feed.created_at, false
  from feed;
end;
$$;

do $$
declare
  waiting bigint[];
begin
  select array_agg(o.id) into waiting
  from public.event_delivery_outstanding o
  where o.feed and not exists (select from public.event_recipients_written w where w.event_id = o.id);

  perform 1 from public.events e where e.id = any (waiting) order by e.id for no key update;

  with feed as (
    select d.id, d.project_key, d.created_at,
      d.attempt_count <> 0 or coalesce(cardinality(d.published_destinations), 0) <> 0
        or coalesce(d.refused_destinations, '{}'::jsonb) <> '{}'::jsonb as tried
    from public.event_delivery d
    where d.id = any (waiting) and d.published_at is null
  ), marked as (
    insert into public.event_recipients_written (event_id) select feed.id from feed
  )
  insert into public.event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at, first_try_unknown)
  select feed.id, 'role', 'legion-' || lower(feed.project_key collate "C") || '-controller', 'controller', 1, false, false, feed.created_at, feed.tried
  from feed
  order by feed.id
  on conflict (event_id, addressee_kind, md5(addressee)) do nothing;
end;
$$;
