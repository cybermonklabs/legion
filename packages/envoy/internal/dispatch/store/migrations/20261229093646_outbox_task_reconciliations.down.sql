-- 20261229093646_outbox_task_reconciliations.down.sql
-- Run first, before 20261229085820_event_delivery_record.down.sql.
-- No process of a release that carries these migrations may be serving.
-- This permanently deletes dependency-pair send-mode evidence.
-- It refuses while a mapped target is owed or a pair's source is unpublished, since a source sent again without its pair wakes its target twice.
lock table events, event_delivery_state, outbox_task_reconciliations, outbox_task_reconciliation_queue in access exclusive mode;
do $$
begin
    if exists (select from outbox_task_reconciliation_queue) then
        raise exception 'finish owed target reconciliations before removing their queue' using errcode = '55000';
    end if;
    if exists (select from outbox_task_reconciliations r join event_delivery e on e.id = r.source_event_id where e.published_at is null) then
        raise exception 'publish the source event of every pair before removing the pairs' using errcode = '55000';
    end if;
end
$$;

drop trigger outbox_task_reconciliation_scheduled on outbox_task_reconciliations;
drop function outbox_task_reconciliation_scheduled();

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

drop table outbox_task_reconciliation_queue;
drop table outbox_task_reconciliations;
delete from schema_migrations where version in (20261229093646, 20261229165838, 20261229165922);
