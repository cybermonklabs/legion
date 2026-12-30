-- The migrations of these tables sort before the read-role cutover, and a deployed database runs them
-- after it, so neither order leaves the columns readable without this grant.
-- issue_continuations.id, which a page_token names, opens no list by itself: a later page answers
-- only the caller that the row's owner names.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  if to_regclass('public.issue_continuation_keys') is not null then
    grant select (chunk, continuation_id, keys) on public.issue_continuation_keys to dispatch_reader;
  end if;
  if to_regclass('public.issue_continuations') is not null then
    grant select (created_at, expires_at, filters, id, owner, path, projects, route, total)
      on public.issue_continuations to dispatch_reader;
  end if;
  if to_regclass('public.issue_list_times') is not null then
    grant select (closed_at, key, updated_at) on public.issue_list_times to dispatch_reader;
  end if;
end
$$;
