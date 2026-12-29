do $$
declare
  present text[];
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  if to_regclass('public.kept_delivery_forwards') is not null then
    grant select (envelope_id, post_id, post_kind, recorded_at, role, session_id)
      on public.kept_delivery_forwards to dispatch_reader;
  end if;
  if to_regclass('public.outbox_kept_forward_cursor') is not null then
    grant select (id, sequence, stream_id)
      on public.outbox_kept_forward_cursor to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.kept_delivery_expiries') and attnum > 0 and not attisdropped);
  if 'cause' = any (present) then
    grant select (cause) on public.kept_delivery_expiries to dispatch_reader;
  end if;
  if 'delivery_mode' = any (present) then
    grant select (delivery_mode) on public.kept_delivery_expiries to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.comment_deliveries') and attnum > 0 and not attisdropped);
  if 'kept_expiry_envelope_id' = any (present) then
    grant select (kept_expiry_envelope_id) on public.comment_deliveries to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.message_deliveries') and attnum > 0 and not attisdropped);
  if 'kept_expiry_envelope_id' = any (present) then
    grant select (kept_expiry_envelope_id) on public.message_deliveries to dispatch_reader;
  end if;
end
$$;
