-- 20270102041500_search_records_references_key_projects.up.sql — a search that lists an issue and what references it is held to the projects of its key.
--
-- Such a search has the shape references. It counts the project of its key in project_count, and its record keeps none of
-- it, as a search with the shape issue-key does. The stamp now reads the projects of the key for both shapes, as the
-- server's rule of the list of search records does (searchRecordSeenWhereSQL). The rest of the function is that of
-- 20270101164656.
--
-- No record has the shape references before the release that holds this migration, since only its server writes that
-- shape, and its migrations run before it serves. So no stored record needs the stamp again. The release before writes
-- only the shape issue-key and gets the same keys from this function. The function locks no table.
create or replace function public.dispatch_stamp_search_record() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $$
declare
  kept jsonb := coalesce(new.filters->'projects', '[]'::jsonb);
  key_projects text[] := '{}';
begin
  if new.shape in ('issue-key', 'references') then
    key_projects := array(select upper(left(new.words, cut.at)) from generate_series(2, 10) as cut (at) where substr(new.words, cut.at + 1) ~ '^[-\s]*[0-9]{1,9}$' and substr(new.words, cut.at + 1) ~ '[1-9]' and left(new.words, cut.at) ~ '^[A-Za-z][A-Za-z0-9]{1,9}$');
  end if;
  new.filter_project_keys := array(select distinct key from (
    select jsonb_array_elements_text(kept) as key
    union all select new.filters->>'number_project' where new.filters ? 'number_project'
    union all select p.key from public.projects p where p.key = any(key_projects)
  ) named where key is not null order by key);
  new.filter_projects_truncated := coalesce((new.filters->>'project_count')::integer, 0)
    > jsonb_array_length(kept) + (select count(*) from unnest(key_projects) as of_key (key) where not kept ? of_key.key);
  new.names_project := jsonb_array_length(kept) > 0;
  new.maker_key := case
    when new.caller_kind = 'session' then 'session:' || new.caller_id
    when new.caller_kind in ('user', 'token') or
      (new.caller_kind = 'broker-token' and new.caller_id not like 'service:%' and new.caller_id not like 'ci-results:%')
      then 'person:' || public.user_threads_login(new.caller_id)
    else 'deployment' end;
  new.maker_project_key := null;
  if new.caller_kind = 'session' then
    perform 1 from public.agent_sessions s where s.id = new.caller_id for key share;
    if found then
      select s.project_key into new.maker_project_key from public.agent_sessions s where s.id = new.caller_id;
    else
      new.maker_project_key := '*';
    end if;
    if coalesce(new.maker_project_key, '*') = '*' and current_setting('dispatch.key_fill', true) is distinct from 'search_records'
      and not exists (select from public.key_fills fill where fill.table_name = 'search_records' and fill.started_at is not null) then
      new.maker_key := null;
      new.maker_project_key := null;
    end if;
  end if;
  return new;
end
$$;
