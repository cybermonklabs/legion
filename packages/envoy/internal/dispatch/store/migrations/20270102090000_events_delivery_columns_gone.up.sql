-- 20270102090000_events_delivery_columns_gone.up.sql: an event no longer holds how far its delivery is.
--
-- legion-envoy-v102.0.0 may run beside this migration, and no older release may: each older one reads or writes the
-- eight columns. With the columns go five indexes of events, two of them large: events_person_words_destinations and
-- events_person_words_published.
--
-- Two triggers take the place of the bridge between the columns and event_delivery_state. event_delivery_inserted
-- queues an event from the row that the trigger holds, so an ordinary append reads nothing of its event again. It
-- writes the event's state where the writer wrote none, as append_controller_feed does. event_delivery_source_changed
-- takes the event's state row before it schedules, so it waits for a try of the same event that is not committed yet.
--
-- No .down.sql: no release at or above the rollback floor reads or writes these columns. The values of every event
-- stand in event_delivery_state. Going back below the floor needs a backup.
set local lock_timeout = '1s';

create function public.event_delivery_inserted() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    published timestamptz;
    retry timestamptz;
    stands boolean;
    queued boolean := false;
begin
    select s.published_at, s.next_attempt_at into published, retry from public.event_delivery_state s where s.id = new.id;
    stands := found;
    if published is null and (new.payload ->> 'pending') is distinct from 'true' then
        insert into public.event_delivery_queue (id, owner, feed, created_at, next_attempt_at)
        values (new.id, coalesce(new.issue_key, new.artifact_id::text, new.project_key), new.type = 'controller.feed',
                new.created_at, retry)
        on conflict (id) do nothing;
        queued := found;
    end if;
    if not stands then
        insert into public.event_delivery_state (id) values (new.id) on conflict (id) do nothing;
    elsif not queued then
        perform public.event_delivery_schedule(new.id);
    end if;
    return null;
end
$$;
revoke execute on function public.event_delivery_inserted() from public;

create function public.event_delivery_source_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    perform from public.event_delivery_state where id = new.id for no key update;
    perform public.event_delivery_schedule(new.id);
    return null;
end
$$;
revoke execute on function public.event_delivery_source_changed() from public;

drop trigger event_delivery_insert on public.events;
drop trigger event_delivery_legacy on public.events;
drop trigger event_delivery_emptied on public.events;

alter table public.events
  -- legion-envoy-v102.0.0 stopped using events.published_at.
  -- squawk-ignore ban-drop-column
  drop column published_at,
  -- legion-envoy-v102.0.0 stopped using events.attempt_count.
  -- squawk-ignore ban-drop-column
  drop column attempt_count,
  -- legion-envoy-v102.0.0 stopped using events.next_attempt_at.
  -- squawk-ignore ban-drop-column
  drop column next_attempt_at,
  -- legion-envoy-v102.0.0 stopped using events.published_destinations.
  -- squawk-ignore ban-drop-column
  drop column published_destinations,
  -- legion-envoy-v102.0.0 stopped using events.publish_error.
  -- squawk-ignore ban-drop-column
  drop column publish_error,
  -- legion-envoy-v102.0.0 stopped using events.refused_destinations.
  -- squawk-ignore ban-drop-column
  drop column refused_destinations,
  -- legion-envoy-v102.0.0 stopped using events.owed_keys.
  -- squawk-ignore ban-drop-column
  drop column owed_keys,
  -- legion-envoy-v102.0.0 stopped using events.owed_seq.
  -- squawk-ignore ban-drop-column
  drop column owed_seq;

-- squawk-ignore ban-drop-function
drop function public.event_delivery_from_legacy();
-- squawk-ignore ban-drop-function
drop function public.dispatch_person_words_event_keys(text, timestamptz, timestamptz);

create or replace function public.event_delivery_truncated() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    delete from public.event_delivery_queue;
    delete from public.event_delivery_publications;
    delete from public.event_delivery_state;
    return null;
end
$$;

create trigger event_delivery_inserted after insert on public.events
    for each row execute function public.event_delivery_inserted();
create trigger event_delivery_source_changed
    after update of payload, created_at, type, actor, issue_key, artifact_id, project_key on public.events
    for each row execute function public.event_delivery_source_changed();
