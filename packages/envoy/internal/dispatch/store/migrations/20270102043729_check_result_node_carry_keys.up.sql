-- 20270102043729_check_result_node_carry_keys.up.sql: a carry of a check node's pass takes the keys of the pass that it copies, as a carry
-- of a check block's pass does, because it holds that pass's run, surface and negative control. A node's result names no
-- document, so the equality of documents that finds the copied pass matches none for it.
-- Replacing a function locks no table. The release before writes no node's result, so no stored row needs the key fill.
set local lock_timeout = '500ms';
create or replace function public.check_results_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.check_results%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_9_present boolean := false; source_fact_9_project text; source_fact_9_owner text; source_fact_9_parties text[];
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_11_values text[] := '{}'::text[];
source_fact_14_required boolean := false; source_fact_14_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_13_values text[] := '{}'::text[];
source_fact_15_required boolean := false; source_fact_15_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_9.present, false), source_home_9.project, source_home_9.owner, source_home_9.parties into source_0_present, source_fact_9_present, source_fact_9_project, source_fact_9_owner, source_fact_9_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_9 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.check_issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.check_issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.check_issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_2_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.check_artifact_id is distinct from old.check_artifact_id)) then
if (t.check_artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.check_artifact_id is distinct from old.check_artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.check_artifact_id) order by p.id for key share;
  end if;
  select true, array(select (p.subject_project)::text), coalesce((p.subject_project is null and p.owner is null), false), coalesce((p.subject_project is null and p.owner is not null), false), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_1_values, source_fact_3_exists, source_fact_8_required, source_fact_8_parties from public.artifacts p where (p.id = t.check_artifact_id);
  if not found then source_2_present := false; source_fact_1_values := '{}'::text[]; source_fact_3_exists := false; source_fact_8_required := false; source_fact_8_parties := '{}'::text[]; end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.carried_from is distinct from old.carried_from or new.check_artifact_id is distinct from old.check_artifact_id or new.check_block_id is distinct from old.check_block_id or new.created_at is distinct from old.created_at or new.event_seq is distinct from old.event_seq or new.id is distinct from old.id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.carried_from is not null) and (t.check_artifact_id) is not null and (t.check_block_id) is not null and (t.carried_from) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.carried_from is distinct from old.carried_from or new.check_artifact_id is distinct from old.check_artifact_id or new.check_block_id is distinct from old.check_block_id or new.created_at is distinct from old.created_at or new.event_seq is distinct from old.event_seq or new.id is distinct from old.id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.check_results p where (p.check_artifact_id = t.check_artifact_id) and (p.check_block_id = t.check_block_id) and (p.commit_sha = t.carried_from) and (p.verdict = 'pass') and (coalesce(p.event_seq < t.event_seq, (p.created_at, p.id) < (t.created_at, t.id))) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.check_artifact_id = t.check_artifact_id) and (p.check_block_id = t.check_block_id) and (p.commit_sha = t.carried_from) and (p.verdict = 'pass') and (coalesce(p.event_seq < t.event_seq, (p.created_at, p.id) < (t.created_at, t.id))) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_4_exists, source_fact_5_exists, source_fact_10_values, source_fact_11_values, source_fact_14_required, source_fact_14_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.carried_from is distinct from old.carried_from or new.check_artifact_id is distinct from old.check_artifact_id or new.check_block_id is distinct from old.check_block_id or new.created_at is distinct from old.created_at or new.event_seq is distinct from old.event_seq or new.id is distinct from old.id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.carried_from is not null) and (t.check_artifact_id is null) and (t.check_block_id) is not null and (t.carried_from) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.carried_from is distinct from old.carried_from or new.check_artifact_id is distinct from old.check_artifact_id or new.check_block_id is distinct from old.check_block_id or new.created_at is distinct from old.created_at or new.event_seq is distinct from old.event_seq or new.id is distinct from old.id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.check_results p where (p.check_artifact_id is null) and (p.check_block_id = t.check_block_id) and (p.commit_sha = t.carried_from) and (p.verdict = 'pass') and (coalesce(p.event_seq < t.event_seq, (p.created_at, p.id) < (t.created_at, t.id))) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.check_artifact_id is null) and (p.check_block_id = t.check_block_id) and (p.commit_sha = t.carried_from) and (p.verdict = 'pass') and (coalesce(p.event_seq < t.event_seq, (p.created_at, p.id) < (t.created_at, t.id))) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_6_exists, source_fact_7_exists, source_fact_12_values, source_fact_13_values, source_fact_15_required, source_fact_15_parties;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.check_issue_key is not null) and not source_1_present or (t.check_artifact_id is not null) and not source_2_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.check_issue_key is not null) and not source_1_present or (t.check_artifact_id is not null) and not source_2_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_9_project)::text as project, (source_fact_9_owner)::text as owner, (source_fact_9_parties)::text[] as parties where source_fact_9_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.issue_key is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.check_issue_key is not null) and not source_1_present or (t.check_artifact_id is not null) and not source_2_present union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.check_issue_key is not null) and not source_1_present or (t.check_artifact_id is not null) and not source_2_present union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_9_project)::text as project, (source_fact_9_owner)::text as owner, (source_fact_9_parties)::text[] as parties where source_fact_9_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.issue_key is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
select * into k from (select home.project as key_project_key, case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.check_issue_key is not null) and not source_1_present or (t.check_artifact_id is not null) and not source_2_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.check_issue_key is not null) and not source_1_present or (t.check_artifact_id is not null) and not source_2_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_9_project)::text as project, (source_fact_9_owner)::text as owner, (source_fact_9_parties)::text[] as parties where source_fact_9_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.issue_key is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.check_results_row_security_stamp() from public;
