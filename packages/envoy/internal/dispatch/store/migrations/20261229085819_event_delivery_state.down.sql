-- 20261229085819_event_delivery_state.down.sql
-- Run after 20261229093646_outbox_task_reconciliations.down.sql and 20261229085820_event_delivery_record.down.sql.
-- No process of a release that carries these migrations may be serving.
-- Also clear 20261229191607 so an upgrade reinstalls the insert-schedule function bodies.
lock table events, event_delivery_state, event_delivery_rollout in access exclusive mode;
do $$
begin
    if to_regclass('public.outbox_task_reconciliation_queue') is not null then
        raise exception 'remove the target reconciliation schema before delivery state' using errcode = '55000';
    end if;
    if not (select legacy_writes from event_delivery_rollout where one)
       or exists (
           select from event_delivery_state s left join events e on e.id = s.id
           where e.id is null or
               (s.published_at, s.attempt_count, s.next_attempt_at, s.published_destinations,
                s.publish_error, s.refused_destinations, s.owed_keys, s.owed_seq) is distinct from
               (e.published_at, e.attempt_count, e.next_attempt_at, e.published_destinations,
                e.publish_error, e.refused_destinations, e.owed_keys, e.owed_seq)
       ) then
        raise exception 'restore legacy writes and reconcile delivery state before removing it' using errcode = '55000';
    end if;
end
$$;

drop view event_delivery_published;
drop view event_delivery_outstanding;
drop view event_delivery;
drop trigger event_delivery_truncated on events;
drop function event_delivery_truncated();
drop trigger event_delivery_removed on events;
drop function event_delivery_removed();
drop trigger event_delivery_legacy on events;
drop trigger event_delivery_insert on events;
drop function event_delivery_from_legacy();
drop trigger event_delivery_changed on event_delivery_state;
drop function event_delivery_changed();
drop function event_delivery_schedule(bigint);
drop table event_delivery_rollout;
drop table event_delivery_publications;
drop table event_delivery_queue;
drop table event_delivery_state;
delete from schema_migrations where version in (20261229085819, 20261229191607);
