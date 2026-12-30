-- Withdraws the read role's grants on every other column that holds a caller's replay key or the
-- digest that a rerun must present, as 20261228210345_dispatch_reader_task_workflow_columns
-- withdrew those of request_keys. A step of an invocation keeps its physical key in
-- request_key_steps too, and a direct Send keeps its own key beside the message. The kept
-- refusal of a step names the keys of the steps before it, so the role loses the kept answers too.
revoke select (digest) on public.request_invocations from dispatch_reader;
revoke select (step_key, physical_key) on public.request_invocation_steps from dispatch_reader;
revoke select (idempotency_key) on public.request_key_steps from dispatch_reader;
revoke select (response) on public.request_keys from dispatch_reader;
revoke select (send_request_key) on public.message_send_request_keys from dispatch_reader;
-- Only a database that ran an earlier text of 20261204090404 has this column.
do $$
begin
  if exists (select from pg_catalog.pg_attribute where attrelid = to_regclass('public.messages')
      and attname = 'send_request_key' and not attisdropped) then
    revoke select (send_request_key) on public.messages from dispatch_reader;
  end if;
end
$$;
