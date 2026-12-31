-- 20261229085819_event_delivery_state.up.sql

create table event_delivery_state (
    id bigint primary key,
    published_at timestamptz,
    -- squawk-ignore prefer-bigint-over-int
    attempt_count integer not null default 0,
    next_attempt_at timestamptz,
    published_destinations text[] not null default '{}',
    publish_error text,
    refused_destinations jsonb,
    owed_keys text[],
    -- squawk-ignore prefer-bigint-over-int
    owed_seq integer
) with (fillfactor = 70);

create table event_delivery_queue (
    id bigint primary key,
    owner text,
    feed boolean not null,
    created_at timestamptz not null,
    next_attempt_at timestamptz
);
-- squawk-ignore require-concurrent-index-creation
create index event_delivery_queue_fresh on event_delivery_queue (id) where next_attempt_at is null;
-- squawk-ignore require-concurrent-index-creation
create index event_delivery_queue_retry on event_delivery_queue (next_attempt_at, id) where next_attempt_at is not null;
-- squawk-ignore require-concurrent-index-creation
create index event_delivery_queue_owner on event_delivery_queue (owner, feed, id);
-- squawk-ignore require-concurrent-index-creation
create index event_delivery_queue_oldest on event_delivery_queue (created_at, id);

create table event_delivery_publications (
    id bigint primary key,
    published_at timestamptz not null,
    created_at timestamptz not null
);
-- squawk-ignore require-concurrent-index-creation
create index event_delivery_publications_time on event_delivery_publications (published_at, id);
-- squawk-ignore require-concurrent-index-creation
create index event_delivery_publications_created on event_delivery_publications (created_at, id);

create table event_delivery_rollout (
    one boolean primary key default true constraint event_delivery_rollout_one_check check (one),
    cursor_id bigint not null default 0,
    through_id bigint not null default 0,
    seeded boolean not null default false,
    legacy_writes boolean not null default true
);

create function event_delivery_schedule(event_id bigint) returns void language plpgsql as $$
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

create function event_delivery_changed() returns trigger language plpgsql as $$
begin
    perform public.event_delivery_schedule(new.id);
    return null;
end
$$;
create trigger event_delivery_changed after insert or update on event_delivery_state
    for each row execute function event_delivery_changed();

create function event_delivery_from_legacy() returns trigger language plpgsql as $$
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
    insert into public.event_delivery_state
        (id, published_at, attempt_count, next_attempt_at, published_destinations, publish_error, refused_destinations, owed_keys, owed_seq)
    values (new.id, new.published_at, new.attempt_count, new.next_attempt_at, new.published_destinations,
            new.publish_error, new.refused_destinations, new.owed_keys, new.owed_seq)
    on conflict (id) do nothing;
    if tg_op = 'UPDATE' then
        perform from public.event_delivery_state where id = new.id for no key update;
    end if;
    perform public.event_delivery_schedule(new.id);
    return null;
end
$$;
create trigger event_delivery_insert after insert on events for each row execute function event_delivery_from_legacy();
create trigger event_delivery_legacy after update of published_at, attempt_count, next_attempt_at, published_destinations,
    publish_error, refused_destinations, owed_keys, owed_seq, payload, created_at, type, actor,
    issue_key, artifact_id, project_key on events
    for each row execute function event_delivery_from_legacy();

create function event_delivery_removed() returns trigger language plpgsql as $$
begin
    perform from public.event_delivery_state where id = old.id for no key update;
    delete from public.event_delivery_queue where id = old.id;
    delete from public.event_delivery_publications where id = old.id;
    delete from public.event_delivery_state where id = old.id;
    return null;
end
$$;
create trigger event_delivery_removed after delete on events for each row execute function event_delivery_removed();

create function event_delivery_truncated() returns trigger language plpgsql as $$
begin
    if tg_op = 'TRUNCATE' then
        delete from public.event_delivery_queue;
        delete from public.event_delivery_publications;
        delete from public.event_delivery_state;
    elsif (select max(id) from public.events) is not null then
        return null;
    end if;
    update public.event_delivery_rollout set cursor_id = 0, through_id = 0 where one and not seeded;
    return null;
end
$$;
create trigger event_delivery_truncated after truncate on events for each statement execute function event_delivery_truncated();
create trigger event_delivery_emptied after delete on events for each statement execute function event_delivery_truncated();

insert into event_delivery_rollout (one, through_id, seeded)
select true, coalesce(max(id), 0), max(id) is null from events;

create view event_delivery with (security_invoker = true) as
select e.id, e.issue_key, e.seq, e.type, e.actor, e.payload, e.notify, e.created_at, e.artifact_id, e.project_key,
       case when s.id is not null then s.published_at else e.published_at end as published_at,
       case when s.id is not null then s.attempt_count else e.attempt_count end as attempt_count,
       case when s.id is not null then s.next_attempt_at else e.next_attempt_at end as next_attempt_at,
       case when s.id is not null then s.published_destinations else e.published_destinations end as published_destinations,
       case when s.id is not null then s.publish_error else e.publish_error end as publish_error,
       case when s.id is not null then s.refused_destinations else e.refused_destinations end as refused_destinations,
       case when s.id is not null then s.owed_keys else e.owed_keys end as owed_keys,
       case when s.id is not null then s.owed_seq else e.owed_seq end as owed_seq
from events e left join event_delivery_state s on s.id = e.id;

create view event_delivery_outstanding with (security_invoker = true) as
select q.id, q.owner, q.feed, q.created_at, q.next_attempt_at from event_delivery_queue q
union all
select e.id, coalesce(e.issue_key, e.artifact_id::text, e.project_key), e.type = 'controller.feed', e.created_at, e.next_attempt_at
from events e
where not (select seeded from event_delivery_rollout where one)
  and e.published_at is null and (e.payload ->> 'pending') is distinct from 'true'
  and not exists (select from event_delivery_state s where s.id = e.id);

create view event_delivery_published with (security_invoker = true) as
select p.id, p.published_at, p.created_at from event_delivery_publications p
union all
select e.id, e.published_at, e.created_at from events e
where not (select seeded from event_delivery_rollout where one)
  and e.actor ->> 'kind' = 'user'
  and e.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
  and e.published_at is not null and not exists (select from event_delivery_state s where s.id = e.id);

do $$
begin
    if exists (select from pg_roles where rolname = 'dispatch_reader') then
        grant select (id, published_at, attempt_count, next_attempt_at, published_destinations, publish_error,
            refused_destinations, owed_keys, owed_seq) on event_delivery_state to dispatch_reader;
        grant select (id, owner, feed, created_at, next_attempt_at) on event_delivery_queue to dispatch_reader;
        grant select (id, published_at, created_at) on event_delivery_publications to dispatch_reader;
        grant select (one, cursor_id, through_id, seeded, legacy_writes) on event_delivery_rollout to dispatch_reader;
        grant select (id, issue_key, seq, type, actor, payload, notify, created_at, artifact_id, project_key,
            published_at, attempt_count, next_attempt_at, published_destinations, publish_error,
            refused_destinations, owed_keys, owed_seq) on event_delivery to dispatch_reader;
        grant select (id, owner, feed, created_at, next_attempt_at) on event_delivery_outstanding to dispatch_reader;
        grant select (id, published_at, created_at) on event_delivery_published to dispatch_reader;
    end if;
end
$$;
