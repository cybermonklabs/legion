-- owner: platform
-- Keep both protocol-1 callers of owner_lock working: its old result and unused arguments
-- stay, and neither read phase takes a row lock. A conversation file's writer must hold its
-- session key before the write phase can lock the file's row. Placement takes that key
-- exclusively before updating the file. A try must not wait on placement or claim the file.
-- This replaces the body installed by 20261221082654; it takes no table lock.
create or replace function public.owner_lock(lock_mode text, lock_namespace integer, lock_keys text[],
    legacy_window_secs double precision, mark_window_secs double precision)
returns table (locked_key text, legacy_fleet boolean)
language plpgsql as $$
declare
  key_hash integer;
  artifact_id uuid;
begin
  if lock_mode not in ('exclusive', 'shared', 'try') then
    raise exception 'owner_lock: no lock mode %', lock_mode;
  end if;
  legacy_fleet := false;
  if lock_mode = 'try' then
    for locked_key in
      select listed.lock_key
      from pg_catalog.unnest(lock_keys) with ordinality as listed(lock_key, place)
      order by listed.place
    loop
      if lock_namespace = 1331121746 and pg_catalog.starts_with(locked_key, 'artifact:')
        and pg_catalog.pg_input_is_valid(substring(locked_key from 10), 'uuid') then
        artifact_id := substring(locked_key from 10)::uuid;
        if exists (
          select 1 from public.artifacts a where a.id = artifact_id
            and not public.dispatch_try_share_session_key(a.project_key, a.session_id)
        ) then
          continue;
        end if;
      end if;
      if pg_catalog.pg_try_advisory_xact_lock(lock_namespace, pg_catalog.hashtext(locked_key)) then
        return next;
      end if;
    end loop;
    return;
  end if;
  for key_hash in
    select distinct pg_catalog.hashtext(keyed.lock_key)
    from pg_catalog.unnest(lock_keys) as keyed(lock_key)
    order by 1
  loop
    if lock_mode = 'shared' then
      perform pg_catalog.pg_advisory_xact_lock_shared(lock_namespace, key_hash);
    else
      perform pg_catalog.pg_advisory_xact_lock(lock_namespace, key_hash);
    end if;
  end loop;
  -- 1331121746 is the Dispatch owner namespace (0x4F574E52).
  if lock_namespace = 1331121746 and exists (
    select 1 from pg_catalog.unnest(lock_keys) as keyed(lock_key)
    where pg_catalog.starts_with(keyed.lock_key, 'artifact:')
  ) then
    perform public.dispatch_share_session_key(a.project_key, a.session_id)
    from public.artifacts a
    where a.id in (
      select case when pg_catalog.starts_with(keyed.lock_key, 'artifact:')
        and pg_catalog.pg_input_is_valid(substring(keyed.lock_key from 10), 'uuid')
        then substring(keyed.lock_key from 10)::uuid end
      from pg_catalog.unnest(lock_keys) as keyed(lock_key)
    )
    order by a.id;
  end if;
  return next;
end $$;
