-- 20270101160000_going_rows_closed.up.sql: nobody can say what some rows of the command bar were made from: an answer about an
-- issue that an agent held and that no source names, and what a run stored before runs noted their sources. Such a row had no
-- second projects, and every full member reads a row without them once the row policies judge. It takes the mark '!' instead,
-- which no reader has among their projects. While no project is private, and while row security is off, everybody reads it as
-- before.
-- Replacing a function locks no table. The key fill marks the stored rows, and waits before each step for the writes that
-- still ran an earlier stamp. A step that has started walked past rows under that stamp, so it begins again.
-- The key fill then waits until somebody lets it go on: the server of the release before, which runs until this one has taken its
-- place, could otherwise walk such a step under the stamp that it knows and end it, and nobody would begin it again.
set local lock_timeout = '500ms';
create or replace function public.going_plans_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.going_plans%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_exists boolean := false;
source_fact_3_required boolean := false; source_fact_3_parties text[] := '{}'::text[];
source_fact_4_present boolean := false; source_fact_4_project text; source_fact_4_owner text; source_fact_4_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.run_id is distinct from old.run_id)) then
if (t.run_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.run_id is distinct from old.run_id) then
    perform 1 from public.going_runs p where (p.id = t.run_id) order by p.id for key share;
  end if;
  select true, array(select (unnest(p.target_project_keys))::text), coalesce((p.shape >= 2), false), coalesce(((p.project_key is null and p.owner is null) or p.target_project_keys is null), false), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[] into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_exists, source_fact_3_required, source_fact_3_parties, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties from public.going_runs p where (p.id = t.run_id);
  if not found then source_0_present := false; source_fact_0_values := '{}'::text[]; source_fact_1_exists := false; source_fact_2_exists := false; source_fact_3_required := false; source_fact_3_parties := '{}'::text[]; source_fact_4_present := false; end if;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select null::text as project where false) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not ((true) and source_fact_1_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_2_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((true) and source_fact_1_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not source_fact_1_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not source_fact_1_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.going_plans_row_security_stamp() from public;
create or replace function public.going_request_sources_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.going_request_sources%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
marked_nobody boolean := false;
source_0_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_15_exists boolean := false;
source_fact_22_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_16_exists boolean := false;
source_2_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_14_exists boolean := false;
source_fact_21_exists boolean := false;
source_fact_33_exists boolean := false;
source_fact_34_required boolean := false; source_fact_34_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_28_required boolean := false; source_fact_28_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_25_exists boolean := false;
source_5_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_3_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_23_exists boolean := false;
source_fact_24_exists boolean := false;
source_fact_29_required boolean := false; source_fact_29_parties text[] := '{}'::text[];
source_fact_30_required boolean := false; source_fact_30_parties text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_6_values text[] := '{}'::text[];
source_fact_13_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_26_exists boolean := false;
source_fact_27_exists boolean := false;
source_fact_31_required boolean := false; source_fact_31_parties text[] := '{}'::text[];
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_7_present boolean := false;
source_fact_35_present boolean := false; source_fact_35_project text; source_fact_35_owner text; source_fact_35_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.request_id is distinct from old.request_id or new.kind is distinct from old.kind or new.item_id is distinct from old.item_id); copy_replacing := (new.kind is distinct from old.kind or new.item_id is distinct from old.item_id); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
if tg_op = 'UPDATE' and copy_replacing then
  new.copied_project_keys := null;
  new.copied_owner_required := null;
  new.copied_parties := null;
end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) and (t.kind = 'session' and t.item_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.item_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.item_id));
  end if;
end if;
t := new;
marked_nobody := coalesce((t.kind = 'issue' and not exists (select from public.going_request_sources agent where agent.request_id = t.request_id and agent.kind = 'session')
  and case when t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null
    then exists (select from public.issues held where held.key = t.item_id and held.claimed_by ->> 'kind' = 'session')
    else t.target_project_keys is null or '!' = any(t.target_project_keys) end), false);
if tg_op = 'UPDATE' and not was_unfilled then was_unfilled := ('!' = any(old.target_project_keys)) and not marked_nobody; end if;
if tg_op = 'UPDATE' then
  t.target_project_keys := old.target_project_keys;
  t.copied_project_keys := case when not copy_replacing then old.copied_project_keys end;
elsif new.target_project_keys is null then
  t.copied_project_keys := null;
end if;
t := new;
t := new;
if true then
if (t.kind = 'project') and (t.item_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.item_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_8_values, source_fact_15_exists, source_fact_22_exists;
end if;
end if;
if true then
if (t.kind = 'issue') and (t.item_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.item_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_9_exists, source_fact_16_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.kind = 'session') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.agent_sessions p where (p.id = t.item_id) order by p.id for key share;
  end if;
  select true, array(select (p.project_key)::text), coalesce((p.project_key is not null), false), coalesce((p.project_key is null and p.owner is null), false), true, coalesce((p.project_key is null and p.owner is not null), false), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_7_values, source_fact_14_exists, source_fact_21_exists, source_fact_33_exists, source_fact_34_required, source_fact_34_parties from public.agent_sessions p where (p.id = t.item_id);
  if not found then source_2_present := false; source_fact_7_values := '{}'::text[]; source_fact_14_exists := false; source_fact_21_exists := false; source_fact_33_exists := false; source_fact_34_required := false; source_fact_34_parties := '{}'::text[]; end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.kind = 'document') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.artifacts p where (p.id::text = t.item_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = t.item_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_values, source_fact_10_exists, source_fact_17_exists, source_fact_28_required, source_fact_28_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.kind = 'ask') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.asks p where (p.id::text = t.item_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.item_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.project_key is null), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!') into source_4_present, source_fact_4_values, source_fact_12_exists, source_fact_19_exists, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.kind = 'comment') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.comments p where (p.id::text = t.item_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.item_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_5_present, source_fact_2_values, source_fact_3_values, source_fact_11_exists, source_fact_18_exists, source_fact_23_exists, source_fact_24_exists, source_fact_29_required, source_fact_29_parties, source_fact_30_required, source_fact_30_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.kind = 'message') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.messages p where (p.id::text = t.item_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.item_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_6_present, source_fact_5_values, source_fact_6_values, source_fact_13_exists, source_fact_20_exists, source_fact_26_exists, source_fact_27_exists, source_fact_31_required, source_fact_31_parties, source_fact_32_required, source_fact_32_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id)) then
if (t.request_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id) then
    perform 1 from public.going_requests p where (p.id = t.request_id) order by p.id for key share;
  end if;
  select true, true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[] into source_7_present, source_fact_35_present, source_fact_35_project, source_fact_35_owner, source_fact_35_parties from public.going_requests p where (p.id = t.request_id);
  if not found then source_7_present := false; source_fact_35_present := false; end if;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not ((not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_19_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_21_exists and not source_fact_22_exists) and ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_34_parties as parties where source_fact_34_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_34_parties as parties where source_fact_34_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_34_parties as parties where source_fact_34_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_19_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_21_exists and not source_fact_22_exists) and ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_35_project)::text as project, (source_fact_35_owner)::text as owner, (source_fact_35_parties)::text[] as parties where source_fact_35_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_7_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_19_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_21_exists and not source_fact_22_exists) and ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_34_parties as parties where source_fact_34_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_34_parties as parties where source_fact_34_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_34_parties as parties where source_fact_34_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_35_project)::text as project, (source_fact_35_owner)::text as owner, (source_fact_35_parties)::text[] as parties where source_fact_35_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_7_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_19_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_21_exists and not source_fact_22_exists) and ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_35_project)::text as project, (source_fact_35_owner)::text as owner, (source_fact_35_parties)::text[] as parties where source_fact_35_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_7_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.going_request_sources_row_security_stamp() from public;
create or replace function public.going_requests_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.going_requests%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
  awaited boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_4_present boolean := false; source_fact_4_project text; source_fact_4_owner text; source_fact_4_parties text[];
source_1_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_3_exists boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_2_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_2_exists boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.author is distinct from old.author or new.project is distinct from old.project or new.words is distinct from old.words or new.writer_origin is distinct from old.writer_origin or new.writer_person is distinct from old.writer_person or new.writer_project is distinct from old.writer_project or new.writer_recorded is distinct from old.writer_recorded); copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if tg_op = 'INSERT' or replacing then
  new.writer_origin := null;
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.author)->>'project';
    new.writer_person := case when (t.author)->>'kind' = 'user' then (t.author)->>'id' end;
    new.writer_recorded := false;
  end if;
else
  new.writer_origin := old.writer_origin;
end if;
t := new;
if tg_op = 'INSERT' or replacing or was_unfilled or new.writer_project_known is null then
  select * into recorded_writer from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (null::text)::text, t.writer_origin);
  awaited := recorded_writer.awaited;
end if;
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := recorded_writer.writer_project;
  new.writer_project_known := recorded_writer.writer_project_known;
  new.recipient_project := recorded_writer.recipient_project;
end if;
t := new;
if true then
if (t.project) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project) and ((nullif(current_setting('dispatch.viewer_open', true), '') is null or p.key = any((select public.dispatch_viewer_projects())::text[]))) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_4.present, false), source_home_4.project, source_home_4.owner, source_home_4.parties into source_0_present, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_4 on true;
end if;
end if;
if true then
if (t.id) is not null then
  with source_rows as materialized (select p.owner, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_request_sources p where (p.request_id = t.id)) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where '!' = any(p.target_project_keys)), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_1_exists, source_fact_3_exists, source_fact_6_values, source_fact_8_required, source_fact_8_parties;
end if;
end if;
if true then
if (t.id) is not null then
  with source_rows as materialized (select p.owner, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_request_posts p where (p.request_id = t.id)) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where '!' = any(p.target_project_keys)), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_0_exists, source_fact_2_exists, source_fact_5_values, source_fact_7_required, source_fact_7_parties;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (true) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_2_exists and not source_fact_3_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (true) or copy_pending then
  if exists (select from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (source_fact_0_exists or source_fact_1_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (source_fact_0_exists or source_fact_1_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (source_fact_0_exists or source_fact_1_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties, (case when source_fact_4_project is null and source_fact_4_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_4_project is null and source_fact_4_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_4_present union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 2 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (source_fact_0_exists or source_fact_1_exists) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (source_fact_0_exists or source_fact_1_exists) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (source_fact_0_exists or source_fact_1_exists) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties, (case when source_fact_4_project is null and source_fact_4_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_4_project is null and source_fact_4_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_4_present union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 2 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (source_fact_0_exists or source_fact_1_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (source_fact_0_exists or source_fact_1_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (source_fact_0_exists or source_fact_1_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties, (case when source_fact_4_project is null and source_fact_4_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_4_project is null and source_fact_4_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_4_present and (t.writer_decides is distinct from true) union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
if awaited and (new.project_key is null or new.writer_decides) and current_setting('dispatch.key_fill', true) is distinct from 'going_requests' then
  if not exists (select from public.key_fills fill where fill.table_name = 'going_requests' and fill.started_at is not null) then
    new.project_key := null;
    new.writer_decides := null;
    new.owner := null;
    new.parties := null;
    if (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text like 'session:_%' then new.writer_origin := 'conversation'; end if;
  end if;
end if;
return new;
end
$$;
revoke all on function public.going_requests_row_security_stamp() from public;
create or replace function public.going_run_events_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.going_run_events%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_8_present boolean := false; source_fact_8_project text; source_fact_8_owner text; source_fact_8_parties text[];
source_1_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_3_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_10_values text[] := '{}'::text[];
source_fact_11_required boolean := false; source_fact_11_parties text[] := '{}'::text[];
source_fact_12_required boolean := false; source_fact_12_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.run_id is distinct from old.run_id)) then
if (t.run_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.run_id is distinct from old.run_id) then
    perform 1 from public.going_runs p where (p.id = t.run_id) order by p.id for key share;
  end if;
  select true, array(select (unnest(p.target_project_keys))::text), coalesce((p.shape >= 2), false), coalesce(((p.project_key is null and p.owner is null) or p.target_project_keys is null), false), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[] into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_8_present, source_fact_8_project, source_fact_8_owner, source_fact_8_parties from public.going_runs p where (p.id = t.run_id);
  if not found then source_0_present := false; source_fact_0_values := '{}'::text[]; source_fact_1_exists := false; source_fact_4_exists := false; source_fact_7_required := false; source_fact_7_parties := '{}'::text[]; source_fact_8_present := false; end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name or new.run_id is distinct from old.run_id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.name = 'plan') and (t.run_id) is not null and (t.data ->> 'plan') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name or new.run_id is distinct from old.run_id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.going_plans p where (p.run_id = t.run_id) and (p.plan::text = t.data ->> 'plan') order by p.run_id, p.plan for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_plans p where (p.run_id = t.run_id) and (p.plan::text = t.data ->> 'plan') order by p.run_id, p.plan) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key = '!'), exists (select from source_rows p where '!' = any(p.target_project_keys)), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_2_exists, source_fact_3_exists, source_fact_5_exists, source_fact_6_exists, source_fact_9_values, source_fact_10_values, source_fact_11_required, source_fact_11_parties, source_fact_12_required, source_fact_12_parties;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not ((not source_fact_5_exists and not source_fact_6_exists) and source_fact_1_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_11_parties as parties where source_fact_11_required union all select source_fact_12_parties as parties where source_fact_12_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_11_parties as parties where source_fact_11_required union all select source_fact_12_parties as parties where source_fact_12_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_11_parties as parties where source_fact_11_required union all select source_fact_12_parties as parties where source_fact_12_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_4_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_5_exists and not source_fact_6_exists) and source_fact_1_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not source_fact_1_exists or source_fact_2_exists or source_fact_3_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not source_fact_1_exists or source_fact_2_exists or source_fact_3_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_8_project)::text as project, (source_fact_8_owner)::text as owner, (source_fact_8_parties)::text[] as parties where source_fact_8_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_4_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_5_exists and not source_fact_6_exists) and source_fact_1_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not source_fact_1_exists or source_fact_2_exists or source_fact_3_exists) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not source_fact_1_exists or source_fact_2_exists or source_fact_3_exists) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_11_parties as parties where source_fact_11_required union all select source_fact_12_parties as parties where source_fact_12_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_11_parties as parties where source_fact_11_required union all select source_fact_12_parties as parties where source_fact_12_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_11_parties as parties where source_fact_11_required union all select source_fact_12_parties as parties where source_fact_12_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_8_project)::text as project, (source_fact_8_owner)::text as owner, (source_fact_8_parties)::text[] as parties where source_fact_8_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_4_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_5_exists and not source_fact_6_exists) and source_fact_1_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not source_fact_1_exists or source_fact_2_exists or source_fact_3_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not source_fact_1_exists or source_fact_2_exists or source_fact_3_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_8_project)::text as project, (source_fact_8_owner)::text as owner, (source_fact_8_parties)::text[] as parties where source_fact_8_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.going_run_events_row_security_stamp() from public;
create or replace function public.going_run_steps_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.going_run_steps%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_exists boolean := false;
source_fact_3_required boolean := false; source_fact_3_parties text[] := '{}'::text[];
source_fact_4_present boolean := false; source_fact_4_project text; source_fact_4_owner text; source_fact_4_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.run_id is distinct from old.run_id)) then
if (t.run_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.run_id is distinct from old.run_id) then
    perform 1 from public.going_runs p where (p.id = t.run_id) order by p.id for key share;
  end if;
  select true, array(select (unnest(p.target_project_keys))::text), coalesce((p.shape >= 2), false), coalesce(((p.project_key is null and p.owner is null) or p.target_project_keys is null), false), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[] into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_exists, source_fact_3_required, source_fact_3_parties, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties from public.going_runs p where (p.id = t.run_id);
  if not found then source_0_present := false; source_fact_0_values := '{}'::text[]; source_fact_1_exists := false; source_fact_2_exists := false; source_fact_3_required := false; source_fact_3_parties := '{}'::text[]; source_fact_4_present := false; end if;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select null::text as project where false) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not ((true) and source_fact_1_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_2_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((true) and source_fact_1_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not source_fact_1_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not source_fact_1_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.going_run_steps_row_security_stamp() from public;

do $$
begin
  update key_fills set next_block = 0, stale = 0, done_at = null
  where started_at is not null and table_name in ('going_events', 'going_plan_landings', 'going_plan_rows', 'going_plans', 'going_request_posts', 'going_request_sources', 'going_requests', 'going_run_events', 'going_run_steps', 'going_runs');
  if found then
    update key_fill_control set paused = false;
  end if;
end
$$;
