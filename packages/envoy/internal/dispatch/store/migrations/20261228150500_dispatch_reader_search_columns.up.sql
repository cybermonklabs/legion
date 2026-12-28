-- Every column here comes from a migration numbered below the read role's cutover, 20261224052013,
-- which does not name it.
do $$
declare
  present text[];
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.meaning_vectors') and attnum > 0 and not attisdropped);
  if 'comment_bits' = any (present) and 'document_bits' = any (present) then
    grant select (comment_bits, document_bits) on public.meaning_vectors to dispatch_reader;
  end if;
  if 'text_repeat' = any (present) then
    grant select (text_repeat) on public.meaning_vectors to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.meaning_vectors_owner_repairs') and attnum > 0 and not attisdropped);
  if 'order_at' = any (present) then
    grant select (order_at) on public.meaning_vectors_owner_repairs to dispatch_reader;
  end if;
  if to_regclass('public.meaning_vectors_repeat_queue') is not null then
    grant select (id, kind, owner_id, project_key, queued_at)
      on public.meaning_vectors_repeat_queue to dispatch_reader;
  end if;
  if to_regclass('public.meaning_vectors_residency') is not null then
    grant select (epoch, graph_filenode, graph_oid, partition_filenode, partition_oid, read_at)
      on public.meaning_vectors_residency to dispatch_reader;
  end if;
  if to_regclass('public.meaning_vectors_residency_epochs') is not null then
    grant select (epoch, server_started, singleton)
      on public.meaning_vectors_residency_epochs to dispatch_reader;
  end if;
  if to_regclass('public.meaning_vectors_stale_sweep') is not null then
    grant select (after_kind, after_owner, done, done_at, singleton)
      on public.meaning_vectors_stale_sweep to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.related_checks') and attnum > 0 and not attisdropped);
  if 'cross_project_ms' = any (present) then
    grant select (cross_project_drop_reason, cross_project_dropped, cross_project_ms)
      on public.related_checks to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.search_records') and attnum > 0 and not attisdropped);
  if 'degraded' = any (present) then
    grant select (degraded, degraded_cause) on public.search_records to dispatch_reader;
  end if;
end
$$;
