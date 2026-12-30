-- These columns hold copies of the key that repeats a request, or the digest that the server
-- checks beside it. request_keys, whose values they copy, is unreadable to the read role already.
-- - message_send_request_keys.send_request_key, and messages.send_request_key where an earlier
--   text of 20261204090404_message_send_request_key made it: the key of a message's send.
-- - request_invocations.invocation_id and digest: the key and the digest of an invocation.
-- - request_invocation_steps.physical_key: the request_keys key of each step.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  revoke select (send_request_key) on public.message_send_request_keys from dispatch_reader;
  if exists (select from pg_catalog.pg_attribute
    where attrelid = 'public.messages'::regclass and attname = 'send_request_key' and not attisdropped) then
    revoke select (send_request_key) on public.messages from dispatch_reader;
  end if;
  revoke select (invocation_id, digest) on public.request_invocations from dispatch_reader;
  revoke select (physical_key) on public.request_invocation_steps from dispatch_reader;
end
$$;
