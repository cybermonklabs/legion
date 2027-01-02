-- 20261229191607_event_delivery_insert_schedule.up.sql
-- Queue an inserted event from the row its trigger holds, so scheduling does not read it back: neither for a build
-- that writes no delivery state, whose state row the trigger writes, nor for one whose append writes the state row in
-- its own statement, which stands before the trigger runs. event_delivery_schedule runs for an insert only where the
-- trigger wrote no queue row (a pending or a published event, or a queue row of that id from before) or where the
-- standing state row says something else than the event.

create or replace function event_delivery_changed() returns trigger language plpgsql as $$
begin
    if tg_op = 'INSERT' and new.published_at is null and exists (
        select from public.event_delivery_queue q
        where q.id = new.id and q.next_attempt_at is not distinct from new.next_attempt_at
    ) then
        return null;
    end if;
    perform public.event_delivery_schedule(new.id);
    return null;
end
$$;

create or replace function event_delivery_from_legacy() returns trigger language plpgsql as $$
declare
    queued boolean := false;
begin
    if tg_op = 'UPDATE' and not (select legacy_writes from public.event_delivery_rollout where one) then
        if (new.published_at, new.attempt_count, new.next_attempt_at, new.published_destinations,
            new.publish_error, new.refused_destinations, new.owed_keys, new.owed_seq) is distinct from
           (old.published_at, old.attempt_count, old.next_attempt_at, old.published_destinations,
            old.publish_error, old.refused_destinations, old.owed_keys, old.owed_seq) then
            raise exception 'legacy outbox writes are disabled; use a state-aware build' using errcode = '55000';
        end if;
        perform from public.event_delivery_state where id = new.id for no key update;
        perform public.event_delivery_schedule(new.id);
        return null;
    end if;
    if tg_op = 'UPDATE' and
       (new.published_at, new.attempt_count, new.next_attempt_at, new.published_destinations,
        new.publish_error, new.refused_destinations, new.owed_keys, new.owed_seq) is distinct from
       (old.published_at, old.attempt_count, old.next_attempt_at, old.published_destinations,
        old.publish_error, old.refused_destinations, old.owed_keys, old.owed_seq) then
        update public.event_delivery_state stored set
            published_at = new.published_at, attempt_count = new.attempt_count,
            next_attempt_at = new.next_attempt_at, published_destinations = new.published_destinations,
            publish_error = new.publish_error, refused_destinations = new.refused_destinations,
            owed_keys = new.owed_keys, owed_seq = new.owed_seq
        where stored.id = new.id and
            (stored.published_at, stored.attempt_count, stored.next_attempt_at, stored.published_destinations,
             stored.publish_error, stored.refused_destinations, stored.owed_keys, stored.owed_seq) is distinct from
            (new.published_at, new.attempt_count, new.next_attempt_at, new.published_destinations,
             new.publish_error, new.refused_destinations, new.owed_keys, new.owed_seq);
    end if;
    if tg_op = 'INSERT' and new.published_at is null and (new.payload ->> 'pending') is distinct from 'true' then
        insert into public.event_delivery_queue (id, owner, feed, created_at, next_attempt_at)
        values (new.id, coalesce(new.issue_key, new.artifact_id::text, new.project_key), new.type = 'controller.feed',
                new.created_at, new.next_attempt_at)
        on conflict (id) do nothing;
        queued := found;
    end if;
    insert into public.event_delivery_state
        (id, published_at, attempt_count, next_attempt_at, published_destinations, publish_error, refused_destinations, owed_keys, owed_seq)
    values (new.id, new.published_at, new.attempt_count, new.next_attempt_at, new.published_destinations,
            new.publish_error, new.refused_destinations, new.owed_keys, new.owed_seq)
    on conflict (id) do nothing;
    if tg_op = 'INSERT' and found then
        return null;
    end if;
    if queued then
        perform from public.event_delivery_state stored
        where stored.id = new.id and stored.published_at is null
          and stored.next_attempt_at is not distinct from new.next_attempt_at;
        if found then
            return null;
        end if;
    end if;
    if tg_op = 'UPDATE' then
        perform from public.event_delivery_state where id = new.id for no key update;
    end if;
    perform public.event_delivery_schedule(new.id);
    return null;
end
$$;
