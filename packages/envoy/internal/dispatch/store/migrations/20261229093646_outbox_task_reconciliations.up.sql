-- 20261229093646_outbox_task_reconciliations.up.sql
-- Store dependency-pair identity and schedule exactly the unpublished mapped target events.

create table outbox_task_wake_sources (
    event_id bigint primary key references events (id) on delete cascade check (event_id > 0)
);

create table outbox_task_reconciliations (
    source_event_id bigint not null references events (id) on delete cascade constraint outbox_task_reconciliations_source_check check (source_event_id > 0),
    target_issue text not null,
    target_event_id bigint unique references events (id) on delete cascade constraint outbox_task_reconciliations_target_check check (target_event_id > 0),
    legacy_subject text,
    primary key (source_event_id, target_issue),
    check ((target_event_id is not null) <> (legacy_subject is not null)),
    check (legacy_subject is null or legacy_subject <> '')
);

-- squawk-ignore require-concurrent-index-creation
create index outbox_task_reconciliations_target on outbox_task_reconciliations (target_issue, target_event_id)
    where target_event_id is not null;

create table outbox_task_reconciliation_queue (
    id bigint primary key references outbox_task_reconciliations (target_event_id) on delete cascade,
    owner text not null,
    created_at timestamptz not null,
    next_attempt_at timestamptz
);
-- squawk-ignore require-concurrent-index-creation
create index outbox_task_reconciliation_queue_fresh on outbox_task_reconciliation_queue (id) where next_attempt_at is null;
-- squawk-ignore require-concurrent-index-creation
create index outbox_task_reconciliation_queue_retry on outbox_task_reconciliation_queue (next_attempt_at, id) where next_attempt_at is not null;
-- squawk-ignore require-concurrent-index-creation
create index outbox_task_reconciliation_queue_owner on outbox_task_reconciliation_queue (owner, id);
-- squawk-ignore require-concurrent-index-creation
create index outbox_task_reconciliation_queue_oldest on outbox_task_reconciliation_queue (created_at, id);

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
    if delivery.published_at is null and source.type = 'workflow.task.dependency_changed'
       and source.payload ->> 'pending' = 'true'
       and exists (select from public.outbox_task_reconciliations r
                   where r.target_event_id = event_id and r.target_issue = source.issue_key) then
        delete from public.outbox_task_reconciliation_queue q where q.id = event_id
          and (q.owner, q.created_at, q.next_attempt_at) is distinct from
              (source.issue_key, source.created_at, delivery.next_attempt_at);
        insert into public.outbox_task_reconciliation_queue (id, owner, created_at, next_attempt_at)
        values (event_id, source.issue_key, source.created_at, delivery.next_attempt_at)
        on conflict (id) do nothing;
    else
        delete from public.outbox_task_reconciliation_queue where id = event_id;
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

create function outbox_task_reconciliation_scheduled() returns trigger language plpgsql as $$
begin
    if new.target_event_id is not null then
        perform from public.event_delivery_state where id = new.target_event_id for no key update;
        perform public.event_delivery_schedule(new.target_event_id);
    end if;
    return null;
end
$$;
create trigger outbox_task_reconciliation_scheduled after insert on outbox_task_reconciliations
    for each row execute function outbox_task_reconciliation_scheduled();
