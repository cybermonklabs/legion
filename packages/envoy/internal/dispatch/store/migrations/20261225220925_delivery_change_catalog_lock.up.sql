-- Keep direct delivery changes and pending drains on the catalog advisory key (6900, 0),
-- even when public precedes pg_catalog in search_path. CREATE OR REPLACE preserves both
-- signatures and their existing callers during a rolling release. No stored row is read or
-- rewritten by this migration.
CREATE OR REPLACE FUNCTION public.delivery_change_log(p_kind pg_catalog.text, p_run_kind pg_catalog.text, p_repo pg_catalog.text, p_ref pg_catalog.text, p_old pg_catalog.timestamptz, p_new pg_catalog.timestamptz) RETURNS pg_catalog.void
    LANGUAGE plpgsql
    AS $$
begin
  perform pg_catalog.pg_advisory_xact_lock(6900, 0);
  insert into delivery_changes (kind, run_kind, repo, ref, t_old, t_new)
    values (p_kind, p_run_kind, p_repo, p_ref, p_old, p_new);
  perform pg_notify('delivery_changes', '');
end $$;

CREATE OR REPLACE FUNCTION public.delivery_changes_drain(p_batch pg_catalog.int4) RETURNS pg_catalog.int8
    LANGUAGE plpgsql
    AS $$
declare
  moved bigint;
begin
  if not exists (select 1 from delivery_changes_pending) then
    return 0;
  end if;
  perform pg_catalog.pg_advisory_xact_lock(6900, 0);
  with taken as (
    delete from delivery_changes_pending
    where id in (select id from delivery_changes_pending order by id limit p_batch)
    returning id, kind, run_kind, repo, ref, t_old, t_new
  )
  insert into delivery_changes (kind, run_kind, repo, ref, t_old, t_new)
  select kind, run_kind, repo, ref, t_old, t_new from taken order by id;
  get diagnostics moved = row_count;
  if moved > 0 then
    perform pg_notify('delivery_changes', '');
  end if;
  return moved;
end $$;
