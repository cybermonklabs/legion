-- Each search stamp locks its source row in one statement and reads it in the next. A statement that does both can wait
-- for a change of the row and still return the values from before it. The functions stay volatile, so the read after the
-- lock sees what committed during the wait.
create or replace function public.dispatch_stamp_search_record() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  new.filter_project_keys := array(select distinct key from (
    select jsonb_array_elements_text(coalesce(new.filters->'projects', '[]'::jsonb)) as key
    union all select new.filters->>'number_project' where new.filters ? 'number_project'
  ) named where key is not null order by key);
  new.filter_projects_truncated := coalesce((new.filters->>'project_count')::integer, 0)
    > jsonb_array_length(coalesce(new.filters->'projects', '[]'::jsonb));
  new.maker_key := case
    when new.caller_kind = 'session' then 'session:' || new.caller_id
    when new.caller_kind in ('user', 'token') or
      (new.caller_kind = 'broker-token' and new.caller_id not like 'service:%' and new.caller_id not like 'ci-results:%')
      then 'person:' || public.user_threads_login(new.caller_id)
    else 'deployment' end;
  new.maker_project_key := null;
  if new.caller_kind = 'session' then
    perform 1 from public.agent_sessions s where s.id = new.caller_id for key share;
    select s.project_key into new.maker_project_key from public.agent_sessions s where s.id = new.caller_id;
  end if;
  return new;
end
$$;

create or replace function public.dispatch_stamp_search_opened_hit() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  perform 1 from public.search_records r where r.id = new.search_id for key share;
  if not found then raise foreign_key_violation using message = 'the search record is missing'; end if;
  select r.filter_project_keys, r.filter_projects_truncated, r.maker_key, r.maker_project_key
    into new.filter_project_keys, new.filter_projects_truncated, new.maker_key, new.maker_project_key
    from public.search_records r where r.id = new.search_id;
  return new;
end
$$;
