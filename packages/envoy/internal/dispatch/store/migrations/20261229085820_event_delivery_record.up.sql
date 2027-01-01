-- 20261229085820_event_delivery_record.up.sql
create function event_delivery_record(
    event_id bigint, outcome text, attempts integer, delay_seconds double precision, retry_until timestamptz,
    failure text, reached text[], refused jsonb, owed_known boolean, owed text[], owner_seq integer,
    marked boolean, mine boolean, has_recipients boolean, direct_refusal text
) returns table (recorded boolean, closed boolean, warning boolean) language plpgsql as $$
declare
    previous public.event_delivery_state%rowtype;
    result public.event_delivery_state%rowtype;
    legacy boolean;
    source public.events%rowtype;
begin
    select legacy_writes into legacy from public.event_delivery_rollout where one;
    if legacy or not exists (select from public.event_delivery_state where id = event_id) then
        select * into source from public.events where id = event_id for no key update;
        if source.id is null then
            return query select false, false, false;
            return;
        end if;
        insert into public.event_delivery_state
            (id, published_at, attempt_count, next_attempt_at, published_destinations, publish_error, refused_destinations, owed_keys, owed_seq)
        values (source.id, source.published_at, source.attempt_count, source.next_attempt_at, source.published_destinations,
                source.publish_error, source.refused_destinations, source.owed_keys, source.owed_seq)
        on conflict (id) do nothing;
    end if;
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
        if legacy then
            update public.events e set
                published_at = result.published_at, attempt_count = result.attempt_count,
                next_attempt_at = result.next_attempt_at, published_destinations = result.published_destinations,
                publish_error = result.publish_error, refused_destinations = result.refused_destinations,
                owed_keys = result.owed_keys, owed_seq = result.owed_seq
            where e.id = event_id and
                (e.published_at, e.attempt_count, e.next_attempt_at, e.published_destinations,
                 e.publish_error, e.refused_destinations, e.owed_keys, e.owed_seq) is distinct from
                (result.published_at, result.attempt_count, result.next_attempt_at, result.published_destinations,
                 result.publish_error, result.refused_destinations, result.owed_keys, result.owed_seq);
        end if;
    end if;
    return query select true, marked,
        exists (select from jsonb_each_text(refused) f where f.value = direct_refusal)
        and not exists (select from jsonb_each_text(previous.refused_destinations) f where f.value = direct_refusal);
end
$$;

-- It locks as event_delivery_record does, so its caller too takes the events in the order of their ids.
create function event_delivery_lock(event_id bigint) returns setof public.event_delivery_state language plpgsql as $$
declare
    source public.events%rowtype;
begin
    if (select legacy_writes from public.event_delivery_rollout where one)
       or not exists (select from public.event_delivery_state where id = event_id) then
        select * into source from public.events where id = event_id for no key update;
        if source.id is null then
            return;
        end if;
        insert into public.event_delivery_state
            (id, published_at, attempt_count, next_attempt_at, published_destinations, publish_error, refused_destinations, owed_keys, owed_seq)
        values (source.id, source.published_at, source.attempt_count, source.next_attempt_at, source.published_destinations,
                source.publish_error, source.refused_destinations, source.owed_keys, source.owed_seq)
        on conflict (id) do nothing;
    end if;
    return query select * from public.event_delivery_state where id = event_id for no key update;
end
$$;
