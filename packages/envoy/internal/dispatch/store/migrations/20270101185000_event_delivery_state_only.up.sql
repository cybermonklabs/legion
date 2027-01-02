-- 20270101185000_event_delivery_state_only.up.sql: the delivery of an event stands in event_delivery_state alone.
--
-- It turns event_delivery_rollout.legacy_writes off, and takes the eight delivery columns of events out of the views
-- event_delivery, event_delivery_outstanding and event_delivery_published and out of the functions
-- event_delivery_record, event_delivery_lock and event_delivery_schedule. The columns, their indexes and the bridge
-- (event_delivery_from_legacy and its triggers) stay, so the release before this one runs beside this one and can be
-- gone back to: it reads the same views, calls the same functions and asks legacy_writes before each write of an old
-- column.
--
-- Beside the bridge only dispatch_person_words_event_keys still names one of the columns. It searches
-- events.published_destinations, so it finds no event that is sent from here on. dispatch_person_words_form_event_keys
-- searches the same column, and no release calls it, so this file drops it.
--
-- It refuses a database where an event has no row of event_delivery_state, because nothing would copy that event's old
-- values any more. An empty database, or one whose events all have their row, is marked as seeded here.
--
-- Locks: ACCESS EXCLUSIVE on the three views, then on event_delivery_rollout. Every reader of a view waits behind a try
-- that waits, so a wait gives up after 500 ms, before PostgreSQL looks for a deadlock. The views come first, because a
-- reader locks a view before the tables below it. A transaction that read legacy_writes, or wrote an event, holds
-- event_delivery_rollout until it ends. So none that still mirrors into events is open when the flag changes, and the
-- bridge refuses no write of one.
set local lock_timeout = '500ms';

do $$
declare
    missing bigint;
begin
    if (select seeded from public.event_delivery_rollout where one) then
        return;
    end if;
    select e.id into missing
    from public.events e
    where e.id <= (select through_id from public.event_delivery_rollout where one)
      and not exists (select from public.event_delivery_state s where s.id = e.id)
    order by e.id limit 1;
    if missing is not null then
        raise exception using errcode = 'object_not_in_prerequisite_state',
            message = format('event %s has no row in event_delivery_state: the copy of the old events has not ended', missing),
            hint = 'Run legion-envoy-v90.0.0 on this database, and migrate again once event_delivery_rollout.seeded is true.';
    end if;
end
$$;

create or replace function event_delivery_schedule(event_id bigint) returns void language plpgsql as $$
declare
    source record;
    delivery public.event_delivery_state%rowtype;
begin
    select coalesce(e.issue_key, e.artifact_id::text, e.project_key) as owner, e.type, e.actor, e.created_at,
           (e.payload ->> 'pending') is not distinct from 'true' as pending
    into source from public.events e where e.id = event_id;
    if not found then
        return;
    end if;
    select * into delivery from public.event_delivery_state where id = event_id;
    if not found then
        return;
    end if;
    if delivery.published_at is null and not source.pending then
        delete from public.event_delivery_queue q where q.id = event_id
          and (q.owner, q.feed, q.created_at, q.next_attempt_at) is distinct from
              (source.owner, source.type = 'controller.feed', source.created_at, delivery.next_attempt_at);
        insert into public.event_delivery_queue (id, owner, feed, created_at, next_attempt_at)
        values (event_id, source.owner, source.type = 'controller.feed', source.created_at, delivery.next_attempt_at)
        on conflict (id) do nothing;
    else
        delete from public.event_delivery_queue where id = event_id;
    end if;
    if delivery.published_at is not null and source.actor ->> 'kind' = 'user'
       and source.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved') then
        delete from public.event_delivery_publications p where p.id = event_id
          and (p.published_at, p.created_at) is distinct from (delivery.published_at, source.created_at);
        insert into public.event_delivery_publications (id, published_at, created_at)
        values (event_id, delivery.published_at, source.created_at) on conflict (id) do nothing;
    else
        delete from public.event_delivery_publications where id = event_id;
    end if;
end
$$;

create or replace function event_delivery_record(
    event_id bigint, outcome text, attempts integer, delay_seconds double precision, retry_until timestamptz,
    failure text, reached text[], refused jsonb, owed_known boolean, owed text[], owner_seq integer,
    marked boolean, mine boolean, has_recipients boolean, direct_refusal text
) returns table (recorded boolean, closed boolean, warning boolean) language plpgsql as $$
declare
    previous public.event_delivery_state%rowtype;
    result public.event_delivery_state%rowtype;
begin
    select * into previous from public.event_delivery_state where id = event_id for no key update;
    if previous.id is null or previous.published_at is not null
       or not (marked or mine or reached is not null or refused is not null or has_recipients) then
        return query select false, false, false;
        return;
    end if;
    result := previous;
    result.published_destinations := previous.published_destinations || array(
        select t.topic from unnest(reached) with ordinality as t(topic, position)
        where t.topic <> all(previous.published_destinations) order by t.position);
    if refused is not null then
        result.refused_destinations := coalesce(previous.refused_destinations, '{}'::jsonb) || refused;
    end if;
    if mine then
        result.attempt_count := coalesce(attempts, previous.attempt_count);
    end if;
    if marked then
        result.published_at := now();
        result.publish_error := null;
        result.next_attempt_at := null;
    elsif mine then
        if outcome = 'backed_off' then
            result.publish_error := failure;
            result.next_attempt_at := now() + make_interval(secs => delay_seconds);
        elsif outcome = 'blocked' then
            result.next_attempt_at := least(now() + make_interval(secs => delay_seconds), retry_until);
        elsif outcome <> 'owed_again' then
            result.next_attempt_at := null;
        end if;
    end if;
    if owed_known and mine then
        result.owed_keys := coalesce(owed, '{}');
        result.owed_seq := owner_seq;
    end if;
    if outcome = 'owed_again' and result is not distinct from previous then
        return query select false, false, false;
        return;
    end if;
    if result is distinct from previous then
        update public.event_delivery_state s set
            published_at = result.published_at, attempt_count = result.attempt_count,
            next_attempt_at = result.next_attempt_at, published_destinations = result.published_destinations,
            publish_error = result.publish_error, refused_destinations = result.refused_destinations,
            owed_keys = result.owed_keys, owed_seq = result.owed_seq
        where s.id = event_id;
    end if;
    return query select true, marked,
        exists (select from jsonb_each_text(refused) f where f.value = direct_refusal)
        and not exists (select from jsonb_each_text(previous.refused_destinations) f where f.value = direct_refusal);
end
$$;

-- It locks as event_delivery_record does, so its caller too takes the events in the order of their ids.
create or replace function event_delivery_lock(event_id bigint) returns setof public.event_delivery_state language plpgsql as $$
begin
    return query select * from public.event_delivery_state where id = event_id for no key update;
end
$$;

create or replace view event_delivery with (security_invoker = true) as
select e.id, e.issue_key, e.seq, e.type, e.actor, e.payload, e.notify, e.created_at, e.artifact_id, e.project_key,
       s.published_at, s.attempt_count, s.next_attempt_at, s.published_destinations, s.publish_error,
       s.refused_destinations, s.owed_keys, s.owed_seq, e.caused_by
from events e left join event_delivery_state s on s.id = e.id;

create or replace view event_delivery_outstanding with (security_invoker = true) as
select q.id, q.owner, q.feed, q.created_at, q.next_attempt_at from event_delivery_queue q;

create or replace view event_delivery_published with (security_invoker = true) as
select p.id, p.published_at, p.created_at from event_delivery_publications p;

-- squawk-ignore ban-drop-function
drop function public.dispatch_person_words_form_event_keys(text[], timestamptz, timestamptz);

lock table event_delivery_rollout in access exclusive mode nowait;
update event_delivery_rollout set seeded = true, legacy_writes = false where one;
