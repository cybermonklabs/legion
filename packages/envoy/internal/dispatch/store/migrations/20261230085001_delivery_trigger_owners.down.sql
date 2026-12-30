-- Run it before 20261230085000_delivery_trigger_functions_closed.down.sql and before the down files of the migrations
-- that made these functions. None of the five had a setting of its own before the up file.
alter function public.event_delivery_changed() security invoker reset search_path;
alter function public.event_delivery_from_legacy() security invoker reset search_path;
alter function public.event_delivery_removed() security invoker reset search_path;
alter function public.event_delivery_truncated() security invoker reset search_path;
alter function public.outbox_task_reconciliation_scheduled() security invoker reset search_path;

delete from public.schema_migrations where version = 20261230085001;
