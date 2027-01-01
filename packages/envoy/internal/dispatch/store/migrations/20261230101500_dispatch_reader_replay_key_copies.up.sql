-- With a login's replay key a client can repeat that login's request, so the read role reads no such
-- key, and no digest that the server compares beside one. request_keys.idempotency_key and
-- request_digest are closed to it already.
-- - request_key_steps.idempotency_key: that same key, for each step of a request.
-- - request_keys.headers: releases before 63.1.0 stored the answer's Idempotency-Key header there, and
--   a server of one can still write such a row while this migration deploys.
-- - dpop_proofs.htu: the URL that a request's proof signs. GET /request-keys/{key}/received and
--   GET /me/invocations/{id} carry a key in it.
-- - message_send_request_keys.send_request_key, and messages.send_request_key where an earlier
--   text of 20261204090404_message_send_request_key made it: the key of a message's send.
-- - request_invocations.invocation_id and digest: the key and the digest of an invocation.
-- - request_invocation_steps.physical_key: the stored key of an invocation's step, the value that
--   request_keys.idempotency_key holds.
-- - request_invocation_steps.step_key and request_keys.response: a login may use one text as a plain
--   key and as a step's key, and a refused invocation's stored answer names its earlier steps.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  revoke select (idempotency_key) on public.request_key_steps from dispatch_reader;
  revoke select (headers, response) on public.request_keys from dispatch_reader;
  revoke select (htu) on public.dpop_proofs from dispatch_reader;
  revoke select (send_request_key) on public.message_send_request_keys from dispatch_reader;
  if exists (select from pg_catalog.pg_attribute
    where attrelid = 'public.messages'::regclass and attname = 'send_request_key' and not attisdropped) then
    revoke select (send_request_key) on public.messages from dispatch_reader;
  end if;
  revoke select (invocation_id, digest) on public.request_invocations from dispatch_reader;
  revoke select (physical_key, step_key) on public.request_invocation_steps from dispatch_reader;
end
$$;
