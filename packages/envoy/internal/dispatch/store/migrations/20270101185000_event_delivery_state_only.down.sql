-- 20270101185000_event_delivery_state_only.down.sql: the delivery of an event is mirrored into events again.
-- Going back to the release before needs no run of this file: that release works while legacy_writes is off.
-- Run it only to go further back, as "Event delivery state" in the store's README says: no process of any release may
-- be serving, and the eight values of every event are copied into events first. It refuses, and changes nothing, while
-- an event and its state say different things.
lock table events, event_delivery_state, event_delivery_rollout in access exclusive mode;
do $$
begin
    if exists (
        select from events e left join event_delivery_state s on s.id = e.id
        where s.id is null or
            (s.published_at, s.attempt_count, s.next_attempt_at, s.published_destinations,
             s.publish_error, s.refused_destinations, s.owed_keys, s.owed_seq) is distinct from
            (e.published_at, e.attempt_count, e.next_attempt_at, e.published_destinations,
             e.publish_error, e.refused_destinations, e.owed_keys, e.owed_seq)
    ) then
        raise exception 'copy the delivery state of every event into events before the mirror starts again' using errcode = '55000';
    end if;
end
$$;

create or replace function event_delivery_schedule(event_id bigint) returns void language plpgsql as $$
declare
    source public.events%rowtype;
    delivery public.event_delivery_state%rowtype;
begin
    select * into source from public.events where id = event_id;
    select * into delivery from public.event_delivery_state where id = event_id;
    if source.id is null or delivery.id is null then
        return;
    end if;
    if delivery.published_at is null and (source.payload ->> 'pending') is distinct from 'true' then
        delete from public.event_delivery_queue q where q.id = event_id
          and (q.owner, q.feed, q.created_at, q.next_attempt_at) is distinct from
              (coalesce(source.issue_key, source.artifact_id::text, source.project_key), source.type = 'controller.feed', source.created_at, delivery.next_attempt_at);
        insert into public.event_delivery_queue (id, owner, feed, created_at, next_attempt_at)
        values (event_id, coalesce(source.issue_key, source.artifact_id::text, source.project_key), source.type = 'controller.feed', source.created_at, delivery.next_attempt_at)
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

create or replace function event_delivery_lock(event_id bigint) returns setof public.event_delivery_state language plpgsql as $$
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

create or replace view event_delivery with (security_invoker = true) as
select e.id, e.issue_key, e.seq, e.type, e.actor, e.payload, e.notify, e.created_at, e.artifact_id, e.project_key,
       case when s.id is not null then s.published_at else e.published_at end as published_at,
       case when s.id is not null then s.attempt_count else e.attempt_count end as attempt_count,
       case when s.id is not null then s.next_attempt_at else e.next_attempt_at end as next_attempt_at,
       case when s.id is not null then s.published_destinations else e.published_destinations end as published_destinations,
       case when s.id is not null then s.publish_error else e.publish_error end as publish_error,
       case when s.id is not null then s.refused_destinations else e.refused_destinations end as refused_destinations,
       case when s.id is not null then s.owed_keys else e.owed_keys end as owed_keys,
       case when s.id is not null then s.owed_seq else e.owed_seq end as owed_seq,
       e.caused_by
from events e left join event_delivery_state s on s.id = e.id;

create or replace view event_delivery_outstanding with (security_invoker = true) as
select q.id, q.owner, q.feed, q.created_at, q.next_attempt_at from event_delivery_queue q
union all
select e.id, coalesce(e.issue_key, e.artifact_id::text, e.project_key), e.type = 'controller.feed', e.created_at, e.next_attempt_at
from events e
where not (select seeded from event_delivery_rollout where one)
  and e.published_at is null and (e.payload ->> 'pending') is distinct from 'true'
  and not exists (select from event_delivery_state s where s.id = e.id);

create or replace view event_delivery_published with (security_invoker = true) as
select p.id, p.published_at, p.created_at from event_delivery_publications p
union all
select e.id, e.published_at, e.created_at from events e
where not (select seeded from event_delivery_rollout where one)
  and e.actor ->> 'kind' = 'user'
  and e.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
  and e.published_at is not null and not exists (select from event_delivery_state s where s.id = e.id);

create function public.dispatch_person_words_form_event_keys(forms text[], since timestamptz, through timestamptz) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select found.id
    from (
      select t.id, t.created_at
        from public.events t
       where t.actor->>'kind' = 'user' and t.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
         and t.published_destinations && forms
         and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[] or ('*' = any("t"."target_project_keys") and ((select public.dispatch_viewer_open())) and (select public.dispatch_projects_cover_all(((select public.dispatch_viewer_projects()))::text[])))) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
       offset 0
    ) found
   where found.created_at >= since and found.created_at <= through
$$;
revoke all on function public.dispatch_person_words_form_event_keys(text[], timestamptz, timestamptz) from public;
grant execute on function public.dispatch_person_words_form_event_keys(text[], timestamptz, timestamptz) to dispatch_app;

update event_delivery_rollout set legacy_writes = true where one;
delete from schema_migrations where version = 20270101185000;
