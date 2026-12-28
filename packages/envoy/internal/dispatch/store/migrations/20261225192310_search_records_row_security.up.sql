-- Stores the reader rule of search records and opened hits without moving existing rows during migration.
-- FillKeys invokes the stampers in committed batches; nullable old rows stay full-member only.
set local lock_timeout = '500ms';

-- Each search stamp locks its source row in one statement and reads it in the next. A statement that does both can wait
-- for a change of the row and still return the values from before it. The functions stay volatile, so the read after the
-- lock sees what committed during the wait.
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
revoke all on function public.dispatch_stamp_search_record() from public;

create function public.dispatch_stamp_search_opened_hit() returns trigger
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
revoke all on function public.dispatch_stamp_search_opened_hit() from public;

create function public.dispatch_search_record_changes() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if (new.filter_project_keys, new.filter_projects_truncated, new.maker_key, new.maker_project_key)
    is distinct from (old.filter_project_keys, old.filter_projects_truncated, old.maker_key, old.maker_project_key) then
    update public.search_opened_hits set maker_key = new.maker_key where search_id = new.id;
  end if;
  return null;
end
$$;
revoke all on function public.dispatch_search_record_changes() from public;

create function public.dispatch_projects_cover_all(projects text[]) returns boolean
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select not exists (select from public.projects p where not coalesce(p.key = any($1), false))
$$;
revoke all on function public.dispatch_projects_cover_all(text[]) from public;
grant execute on function public.dispatch_projects_cover_all(text[]) to dispatch_app;

create function public.dispatch_search_sees_every_project() returns boolean
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select public.dispatch_projects_cover_all((select public.dispatch_viewer_projects()))
$$;
revoke all on function public.dispatch_search_sees_every_project() from public;
grant execute on function public.dispatch_search_sees_every_project() to dispatch_app;

lock table public.search_records, public.search_opened_hits in access exclusive mode nowait;
alter table public.search_records
  add column filter_project_keys text[],
  add column filter_projects_truncated boolean,
  add column maker_key text,
  add column maker_project_key text;
alter table public.search_opened_hits
  add column filter_project_keys text[],
  add column filter_projects_truncated boolean,
  add column maker_key text,
  add column maker_project_key text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (filter_project_keys, filter_projects_truncated, maker_key, maker_project_key) on public.search_records to dispatch_reader;
    grant select (filter_project_keys, filter_projects_truncated, maker_key, maker_project_key) on public.search_opened_hits to dispatch_reader;
  end if;
end
$$;

create trigger dispatch_stamp_search_record before insert or update on public.search_records
for each row execute function public.dispatch_stamp_search_record();
create trigger dispatch_stamp_search_opened_hit before insert or update on public.search_opened_hits
for each row execute function public.dispatch_stamp_search_opened_hit();
create trigger dispatch_search_record_changes after update on public.search_records
for each row execute function public.dispatch_search_record_changes();

alter table "public"."search_records" enable row level security;
create policy "dispatch_search_records_read" on "public"."search_records" for SELECT to "dispatch_app" using (case when "filter_project_keys" is null or "filter_projects_truncated" is null or "maker_key" is null then ((select public.dispatch_viewer_open())) else (("filter_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or ((select coalesce(jsonb_object_agg(k, 1), '{}') from unnest(((select public.dispatch_viewer_projects()))::text[]) k) ?& "filter_project_keys" and array_position("filter_project_keys", null) is null)) and (cardinality("filter_project_keys") > 0 or ((select public.dispatch_viewer_open()))) and (not "filter_projects_truncated" or (select public.dispatch_projects_cover_all(((select public.dispatch_viewer_projects()))::text[]))) and (case when ((select public.dispatch_viewer_open())) then "maker_key" not like 'session:%' or "maker_project_key" is null or ("maker_project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "maker_project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) else "maker_key" = 'person:' || ((select public.dispatch_viewer_person())) or "maker_key" = 'session:' || ((select public.dispatch_viewer_session())) end) end);
create policy "dispatch_search_records_lock" on "public"."search_records" for UPDATE to "dispatch_app" using (case when "filter_project_keys" is null or "filter_projects_truncated" is null or "maker_key" is null then ((select public.dispatch_viewer_open())) else (("filter_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or ((select coalesce(jsonb_object_agg(k, 1), '{}') from unnest(((select public.dispatch_viewer_projects()))::text[]) k) ?& "filter_project_keys" and array_position("filter_project_keys", null) is null)) and (cardinality("filter_project_keys") > 0 or ((select public.dispatch_viewer_open()))) and (not "filter_projects_truncated" or (select public.dispatch_projects_cover_all(((select public.dispatch_viewer_projects()))::text[]))) and (case when ((select public.dispatch_viewer_open())) then "maker_key" not like 'session:%' or "maker_project_key" is null or ("maker_project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "maker_project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) else "maker_key" = 'person:' || ((select public.dispatch_viewer_person())) or "maker_key" = 'session:' || ((select public.dispatch_viewer_session())) end) end) with check (false);
create policy "dispatch_search_records_others" on "public"."search_records" for ALL to "public" using (not (select public.dispatch_request_role())) with check (not (select public.dispatch_request_role()));
create policy "dispatch_open_role" on "public"."search_records" for ALL to "dispatch_open" using (true) with check (true);
alter table "public"."search_opened_hits" enable row level security;
create policy "dispatch_search_opened_hits_read" on "public"."search_opened_hits" for SELECT to "dispatch_app" using (case when "filter_project_keys" is null or "filter_projects_truncated" is null or "maker_key" is null then ((select public.dispatch_viewer_open())) else (("filter_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or ((select coalesce(jsonb_object_agg(k, 1), '{}') from unnest(((select public.dispatch_viewer_projects()))::text[]) k) ?& "filter_project_keys" and array_position("filter_project_keys", null) is null)) and (cardinality("filter_project_keys") > 0 or ((select public.dispatch_viewer_open()))) and (not "filter_projects_truncated" or (select public.dispatch_projects_cover_all(((select public.dispatch_viewer_projects()))::text[]))) and (case when ((select public.dispatch_viewer_open())) then "maker_key" not like 'session:%' or "maker_project_key" is null or ("maker_project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "maker_project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) else "maker_key" = 'person:' || ((select public.dispatch_viewer_person())) or "maker_key" = 'session:' || ((select public.dispatch_viewer_session())) end) end);
create policy "dispatch_search_opened_hits_insert" on "public"."search_opened_hits" for INSERT to "dispatch_app" with check (exists (select from public.search_records r where r.id = search_id) and (maker_key = 'person:' || (select public.dispatch_viewer_person()) or maker_key = 'session:' || (select public.dispatch_viewer_session()) or maker_key = 'deployment' and (select public.dispatch_viewer_person()) is null or maker_key is null and ((select public.dispatch_viewer_open()) and (select public.dispatch_search_sees_every_project()))));
create policy "dispatch_search_opened_hits_others" on "public"."search_opened_hits" for ALL to "public" using (not (select public.dispatch_request_role())) with check (not (select public.dispatch_request_role()));
create policy "dispatch_open_role" on "public"."search_opened_hits" for ALL to "dispatch_open" using (true) with check (true);
