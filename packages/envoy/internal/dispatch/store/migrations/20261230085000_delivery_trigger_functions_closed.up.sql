-- 20261230085000_delivery_trigger_functions_closed.up.sql: PUBLIC can bind no trigger function of the delivery state.
--
-- It is a migration of its own because it has to be committed before 20261230085001_delivery_trigger_owners
-- looks for bindings, as 20261229060000_trigger_functions_closed says of its own successor.
--
-- Only the rights of functions change. That locks no table, and an image rollback needs nothing.

revoke execute on function public.event_delivery_changed() from public;
revoke execute on function public.event_delivery_from_legacy() from public;
revoke execute on function public.event_delivery_removed() from public;
revoke execute on function public.event_delivery_truncated() from public;
revoke execute on function public.outbox_task_reconciliation_scheduled() from public;
