-- A later result quotes the measurement of the earlier one that it replaces, so a reader of the row needs the projects of
-- both results.
set local lock_timeout = '500ms';
alter table public.check_result_supersessions add column project_key text, add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (project_key, target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.check_result_supersessions to dispatch_reader;
  end if;
end
$$;
create or replace function public.check_result_supersessions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.check_result_supersessions%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_5_required boolean := false; source_fact_5_parties text[] := '{}'::text[];
source_fact_7_present boolean := false; source_fact_7_project text; source_fact_7_owner text; source_fact_7_parties text[];
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_2_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.later_result_id is distinct from old.later_result_id)) then
if (t.later_result_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.later_result_id is distinct from old.later_result_id) then
    perform 1 from public.check_results p where (p.id = t.later_result_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id = t.later_result_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_7.present, false), source_home_7.project, source_home_7.owner, source_home_7.parties into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_5_required, source_fact_5_parties, source_fact_7_present, source_fact_7_project, source_fact_7_owner, source_fact_7_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_7 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.earlier_result_id is distinct from old.earlier_result_id)) then
if (t.earlier_result_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.earlier_result_id is distinct from old.earlier_result_id) then
    perform 1 from public.check_results p where (p.id = t.earlier_result_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id = t.earlier_result_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_1_values, source_fact_2_values, source_fact_4_exists, source_fact_6_required, source_fact_6_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select null::text as project where false) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select home.project as key_project_key, case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_4_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select '!'::text as project where (true) and not source_0_present or (true) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select '!'::text as project where (true) and not source_0_present or (true) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_5_parties as parties where source_fact_5_required union all select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_5_parties as parties where source_fact_5_required union all select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_5_parties as parties where source_fact_5_required union all select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.check_result_supersessions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "earlier_result_id", "later_result_id", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.check_result_supersessions for each row execute function public.check_result_supersessions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.check_result_supersessions for each row when (((old.project_key is null) or old.target_project_keys is null) and ((new.project_key is null) or new.target_project_keys is null)) execute function public.check_result_supersessions_row_security_stamp();
create or replace function public.check_results_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[]; passed bigint;
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) then return null; end if;
  if (old.project_key is null and new.project_key is not null) or (old.target_project_keys is null and new.target_project_keys is not null and new.project_key is not distinct from old.project_key and new.id is not distinct from old.id) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
    if not (started && array['check_result_retractions', 'check_result_supersessions', 'write_suggestions']) then return null; end if;
  end if;
  perform 1 from public.check_results held where held.ctid = new.ctid for update;
if (started is null or 'check_result_retractions' = any(started)) then
update public.check_result_retractions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.result_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_check_result_retractions', (coalesce(nullif(current_setting('dispatch.keys_passed_check_result_retractions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'check_result_retractions' = any(started)) then
update public.check_result_retractions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.result_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_check_result_retractions', (coalesce(nullif(current_setting('dispatch.keys_passed_check_result_retractions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'check_result_supersessions' = any(started)) then
update public.check_result_supersessions t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.later_result_id) or (p.id = t.earlier_result_id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_check_result_supersessions', (coalesce(nullif(current_setting('dispatch.keys_passed_check_result_supersessions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'check_result_supersessions' = any(started)) then
update public.check_result_supersessions t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.later_result_id) or (p.id = t.earlier_result_id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_check_result_supersessions', (coalesce(nullif(current_setting('dispatch.keys_passed_check_result_supersessions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'result' and p.id::text = t.suggested_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_write_suggestions', (coalesce(nullif(current_setting('dispatch.keys_passed_write_suggestions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'result' and p.id::text = t.suggested_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_write_suggestions', (coalesce(nullif(current_setting('dispatch.keys_passed_write_suggestions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
return null;
end
$$;
revoke all on function public.check_results_row_security_propagate() from public;
