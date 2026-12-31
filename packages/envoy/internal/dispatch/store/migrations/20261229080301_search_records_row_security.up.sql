-- 20261229080301_search_records_row_security.up.sql — the projects that a search was held to, and who made it.
--
-- search_records and search_opened_hits get five columns each. filter_project_keys holds the projects
-- that the search named, and filter_projects_truncated says that it named more than the record keeps.
-- names_project says whether it was held to a project at all: a search for a number without a project
-- also names the project that a bare number is looked up in, and shows what it found in every project.
-- maker_key names the person or the agent session that searched, or 'deployment', and maker_project_key
-- the project that the session had at that time. An opened hit copies all five from its record.
--
-- Every new row gets them from a trigger. The columns are empty in the rows from before, and the key
-- fill has the triggers set them in its own batches. While no row of agent_sessions names a project for
-- the session that searched, maker_key stays empty until the fill of search_records has started, and the
-- fill then sets it. From then on a session whose row names no project has none, and one without a row
-- is unknown: its searches get the reserved project '*', for a reader who sees every project.
--
-- Each stamp locks its source row in one statement and reads it in the next. A statement that does both
-- can wait for a change of the row and still return the values from before it.
--
-- The lock stops the reads of both tables for as long as the catalog changes take, and is refused at
-- once where one of them is in use. Nothing reads the columns, and the release before names them
-- nowhere, so a rollback is an image rollback.
set local lock_timeout = '500ms';

create function public.dispatch_stamp_search_record() returns trigger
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
  new.names_project := jsonb_array_length(coalesce(new.filters->'projects', '[]'::jsonb)) > 0;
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
revoke all on function public.dispatch_stamp_search_record() from public;

create function public.dispatch_stamp_search_opened_hit() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  perform 1 from public.search_records r where r.id = new.search_id for key share;
  if not found then raise foreign_key_violation using message = 'the search record is missing'; end if;
  select r.filter_project_keys, r.filter_projects_truncated, r.names_project, r.maker_key, r.maker_project_key
    into new.filter_project_keys, new.filter_projects_truncated, new.names_project, new.maker_key, new.maker_project_key
    from public.search_records r where r.id = new.search_id;
  return new;
end
$$;
revoke all on function public.dispatch_stamp_search_opened_hit() from public;

create function public.dispatch_search_record_changes() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $$
declare
  passed bigint;
begin
  if (new.filter_project_keys, new.filter_projects_truncated, new.names_project, new.maker_key, new.maker_project_key)
    is distinct from (old.filter_project_keys, old.filter_projects_truncated, old.names_project, old.maker_key, old.maker_project_key) then
    update public.search_opened_hits hit set maker_key = new.maker_key
    where search_id = new.id
      and (hit.filter_project_keys, hit.filter_projects_truncated, hit.names_project, hit.maker_key, hit.maker_project_key)
        is distinct from (new.filter_project_keys, new.filter_projects_truncated, new.names_project, new.maker_key, new.maker_project_key)
      and (hit.maker_key is not null
        or exists (select from public.key_fills fill where fill.table_name = 'search_opened_hits' and fill.started_at is not null));
    get diagnostics passed = row_count;
    if current_setting('dispatch.key_fill', true) <> '' then
      perform set_config('dispatch.keys_passed_search_opened_hits',
        (coalesce(nullif(current_setting('dispatch.keys_passed_search_opened_hits', true), ''), '0')::bigint + passed)::text, true);
    end if;
  end if;
  return null;
end
$$;
revoke all on function public.dispatch_search_record_changes() from public;

lock table public.search_records, public.search_opened_hits in access exclusive mode nowait;

alter table public.search_records
  add column filter_project_keys text[],
  add column filter_projects_truncated boolean,
  add column names_project boolean,
  add column maker_key text,
  add column maker_project_key text;
alter table public.search_opened_hits
  add column filter_project_keys text[],
  add column filter_projects_truncated boolean,
  add column names_project boolean,
  add column maker_key text,
  add column maker_project_key text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (filter_project_keys, filter_projects_truncated, names_project, maker_key, maker_project_key) on public.search_records to dispatch_reader;
    grant select (filter_project_keys, filter_projects_truncated, names_project, maker_key, maker_project_key) on public.search_opened_hits to dispatch_reader;
  end if;
end
$$;

create trigger dispatch_stamp_search_record before insert or update on public.search_records
for each row execute function public.dispatch_stamp_search_record();
create trigger dispatch_stamp_search_opened_hit before insert or update on public.search_opened_hits
for each row execute function public.dispatch_stamp_search_opened_hit();
create trigger dispatch_search_record_changes after update on public.search_records
for each row execute function public.dispatch_search_record_changes();
