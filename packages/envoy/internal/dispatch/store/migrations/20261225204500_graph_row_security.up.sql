-- Graph, workflow, priority and backlink rows retain their endpoint protection, and repository rows their targets.
set local lock_timeout = '500ms';
create or replace function public.ask_block_refs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare
  t public.ask_block_refs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_15_exists boolean := false;
source_2_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_fact_34_exists boolean := false;
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_16_exists boolean := false;
source_fact_30_required boolean := false; source_fact_30_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_17_exists boolean := false;
source_fact_31_required boolean := false; source_fact_31_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_37_present boolean := false; source_fact_37_project text; source_fact_37_owner text; source_fact_37_parties text[];
source_6_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_7_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_8_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_9_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_10_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_11_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_12_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_13_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_33_required boolean := false; source_fact_33_parties text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null) or old.target_project_key is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) and (t.to_kind = 'session' and t.to_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.to_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.to_id));
  end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) and ('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and t.to_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.to_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.to_id));
  end if;
end if;
t := new;
t := new;
if true then
if (t.to_kind = 'project') and (t.to_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_12_values, source_fact_27_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') and (t.to_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_15_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_13_values, source_fact_28_exists, source_fact_34_exists, source_fact_35_required, source_fact_35_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_values, source_fact_16_exists, source_fact_30_required, source_fact_30_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_2_values, source_fact_17_exists, source_fact_31_required, source_fact_31_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id)) then
if (t.ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id) then
    perform 1 from public.asks p where (p.id = t.ask_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.ask_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_37.present, false), source_home_37.project, source_home_37.owner, source_home_37.parties into source_5_present, source_fact_37_present, source_fact_37_project, source_fact_37_owner, source_fact_37_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_37 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_6_present, source_fact_5_values, source_fact_20_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_7_present, source_fact_6_values, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_8_present, source_fact_3_values, source_fact_18_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_9_present, source_fact_4_values, source_fact_19_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null) into source_10_present, source_fact_9_values, source_fact_24_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_10_values, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_12_present, source_fact_11_values, source_fact_26_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_7_values, source_fact_22_exists, source_fact_32_required, source_fact_32_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_14_present, source_fact_8_values, source_fact_23_exists, source_fact_33_required, source_fact_33_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_15_present, source_fact_14_values, source_fact_29_exists, source_fact_36_required, source_fact_36_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select home.project as key_project_key, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_34_exists union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_34_exists union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_34_exists union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_37_project)::text as project, (source_fact_37_owner)::text as owner, (source_fact_37_parties)::text[] as parties where source_fact_37_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.target_project_key := k.key_target_project_key;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.ask_block_refs_row_security_stamp() from public;
create or replace function public.block_refs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare
  t public.block_refs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_15_exists boolean := false;
source_2_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_fact_34_exists boolean := false;
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_37_present boolean := false; source_fact_37_project text; source_fact_37_owner text; source_fact_37_parties text[];
source_4_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_16_exists boolean := false;
source_fact_30_required boolean := false; source_fact_30_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_17_exists boolean := false;
source_fact_31_required boolean := false; source_fact_31_parties text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_7_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_8_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_9_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_10_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_11_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_12_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_13_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_33_required boolean := false; source_fact_33_parties text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_key is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) and (t.to_kind = 'session' and t.to_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.to_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.to_id));
  end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) and ('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and t.to_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.to_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.to_id));
  end if;
end if;
t := new;
t := new;
if true then
if (t.to_kind = 'project') and (t.to_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_12_values, source_fact_27_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') and (t.to_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_15_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_13_values, source_fact_28_exists, source_fact_34_exists, source_fact_35_required, source_fact_35_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_37.present, false), source_home_37.project, source_home_37.owner, source_home_37.parties into source_3_present, source_fact_37_present, source_fact_37_project, source_fact_37_owner, source_fact_37_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_37 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_1_values, source_fact_16_exists, source_fact_30_required, source_fact_30_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_5_present, source_fact_2_values, source_fact_17_exists, source_fact_31_required, source_fact_31_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_6_present, source_fact_5_values, source_fact_20_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_7_present, source_fact_6_values, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_8_present, source_fact_3_values, source_fact_18_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_9_present, source_fact_4_values, source_fact_19_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null) into source_10_present, source_fact_9_values, source_fact_24_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_10_values, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_12_present, source_fact_11_values, source_fact_26_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_7_values, source_fact_22_exists, source_fact_32_required, source_fact_32_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_14_present, source_fact_8_values, source_fact_23_exists, source_fact_33_required, source_fact_33_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_15_present, source_fact_14_values, source_fact_29_exists, source_fact_36_required, source_fact_36_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_34_exists union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_34_exists union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_34_exists union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_37_project)::text as project, (source_fact_37_owner)::text as owner, (source_fact_37_parties)::text[] as parties where source_fact_37_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_key := k.key_target_project_key;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.block_refs_row_security_stamp() from public;
create or replace function public.ci_check_runs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.ci_check_runs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.ci_check_runs_row_security_stamp() from public;
create or replace function public.ci_check_suites_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.ci_check_suites%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.ci_check_suites_row_security_stamp() from public;
create or replace function public.ci_commit_statuses_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.ci_commit_statuses%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.ci_commit_statuses_row_security_stamp() from public;
create or replace function public.ci_merged_head_runs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.ci_merged_head_runs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.pull_request is distinct from old.pull_request or new.repo is distinct from old.repo)) then
if (t.pull_request) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.pull_request is distinct from old.pull_request or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.pull_request) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (p.number = t.pull_request) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.ci_merged_head_runs_row_security_stamp() from public;
create or replace function public.ci_workflow_jobs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.ci_workflow_jobs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.ci_workflow_jobs_row_security_stamp() from public;
create or replace function public.ci_workflow_runs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.ci_workflow_runs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.ci_workflow_runs_row_security_stamp() from public;
create or replace function public.comment_block_refs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare
  t public.comment_block_refs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_15_exists boolean := false;
source_2_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_fact_34_exists boolean := false;
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_16_exists boolean := false;
source_fact_30_required boolean := false; source_fact_30_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_17_exists boolean := false;
source_fact_31_required boolean := false; source_fact_31_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_6_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_7_present boolean := false;
source_fact_37_present boolean := false; source_fact_37_project text; source_fact_37_owner text; source_fact_37_parties text[];
source_8_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_9_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_10_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_11_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_12_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_13_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_33_required boolean := false; source_fact_33_parties text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null) or old.target_project_key is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) and (t.to_kind = 'session' and t.to_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.to_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.to_id));
  end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) and ('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and t.to_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.to_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.to_id));
  end if;
end if;
t := new;
t := new;
if true then
if (t.to_kind = 'project') and (t.to_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_12_values, source_fact_27_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') and (t.to_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_15_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_13_values, source_fact_28_exists, source_fact_34_exists, source_fact_35_required, source_fact_35_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_values, source_fact_16_exists, source_fact_30_required, source_fact_30_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_2_values, source_fact_17_exists, source_fact_31_required, source_fact_31_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_5_present, source_fact_5_values, source_fact_20_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_6_present, source_fact_6_values, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id)) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.comment_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_37.present, false), source_home_37.project, source_home_37.owner, source_home_37.parties into source_7_present, source_fact_37_present, source_fact_37_project, source_fact_37_owner, source_fact_37_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_37 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_8_present, source_fact_3_values, source_fact_18_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_9_present, source_fact_4_values, source_fact_19_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null) into source_10_present, source_fact_9_values, source_fact_24_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_10_values, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_12_present, source_fact_11_values, source_fact_26_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_7_values, source_fact_22_exists, source_fact_32_required, source_fact_32_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_14_present, source_fact_8_values, source_fact_23_exists, source_fact_33_required, source_fact_33_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_15_present, source_fact_14_values, source_fact_29_exists, source_fact_36_required, source_fact_36_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select home.project as key_project_key, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_34_exists union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_34_exists union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_34_exists union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_37_project)::text as project, (source_fact_37_owner)::text as owner, (source_fact_37_parties)::text[] as parties where source_fact_37_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.target_project_key := k.key_target_project_key;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.comment_block_refs_row_security_stamp() from public;
create or replace function public.delivery_changes_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.delivery_changes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_6_exists boolean := false;
source_2_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_9_required boolean := false; source_fact_9_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if true then
if (t.kind in ('issue_facts', 'issue_filings')) and (t.repo) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.repo) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_3_values, source_fact_7_exists;
end if;
end if;
if true then
if (t.kind in ('issue_facts', 'issue_filings')) and (t.ref) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.ref) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_2_values, source_fact_6_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.ref is distinct from old.ref or new.repo is distinct from old.repo)) then
if (t.kind = 'pull_request') and (t.ref) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.ref is distinct from old.ref or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number::text = t.ref) and (p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number::text = t.ref) and (p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_0_values, source_fact_4_exists, source_fact_8_required, source_fact_8_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.ref is distinct from old.ref or new.repo is distinct from old.repo)) then
if (t.kind in ('run', 'run_job')) and (t.ref) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.ref is distinct from old.ref or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_runs p where (lower(p.repo) = lower(t.repo)) and (p.run_id::text = t.ref) and (p.run_id = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) order by p.repo, p.run_id for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.delivery_runs p where (lower(p.repo) = lower(t.repo)) and (p.run_id::text = t.ref) and (p.run_id = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) order by p.repo, p.run_id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_values, source_fact_5_exists, source_fact_9_required, source_fact_9_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.delivery_changes_row_security_stamp() from public;
create or replace function public.delivery_pull_requests_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.delivery_pull_requests%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if true then
if (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_0_values, source_fact_1_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.delivery_pull_requests_row_security_stamp() from public;
create or replace function public.delivery_run_jobs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.delivery_run_jobs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id)) then
if (t.repo) is not null and (t.run_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) then
    perform 1 from public.delivery_runs p where (p.repo = t.repo) and (p.run_id = t.run_id) order by p.repo, p.run_id for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.delivery_runs p where (p.repo = t.repo) and (p.run_id = t.run_id) order by p.repo, p.run_id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.delivery_run_jobs_row_security_stamp() from public;
create or replace function public.delivery_run_warnings_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.delivery_run_warnings%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id)) then
if (t.repo) is not null and (t.run_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) then
    perform 1 from public.delivery_runs p where (p.repo = t.repo) and (p.run_id = t.run_id) order by p.repo, p.run_id for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.delivery_runs p where (p.repo = t.repo) and (p.run_id = t.run_id) order by p.repo, p.run_id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.delivery_run_warnings_row_security_stamp() from public;
create or replace function public.delivery_runs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.delivery_runs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo)) then
if (t.pr_number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.pr_number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (p.number = t.pr_number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.delivery_runs_row_security_stamp() from public;
create or replace function public.deploys_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.deploys%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id or new.source is distinct from old.source)) then
if (t.source = 'delivery_run') and (t.run_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id or new.source is distinct from old.source) then
    perform 1 from public.delivery_runs p where (lower(p.repo) = lower(t.repo)) and (p.run_id = t.run_id) order by p.repo, p.run_id for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.delivery_runs p where (lower(p.repo) = lower(t.repo)) and (p.run_id = t.run_id) order by p.repo, p.run_id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.deploys_row_security_stamp() from public;
create or replace function public.graph_nodes_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare
  t public.graph_nodes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_15_exists boolean := false;
source_fact_34_present boolean := false; source_fact_34_project text; source_fact_34_owner text; source_fact_34_parties text[];
source_1_present boolean := false;
source_fact_17_exists boolean := false;
source_fact_36_present boolean := false; source_fact_36_project text; source_fact_36_owner text; source_fact_36_parties text[];
source_2_present boolean := false;
source_fact_18_exists boolean := false;
source_fact_37_present boolean := false; source_fact_37_project text; source_fact_37_owner text; source_fact_37_parties text[];
source_3_present boolean := false;
source_fact_3_exists boolean := false;
source_fact_22_present boolean := false; source_fact_22_project text; source_fact_22_owner text; source_fact_22_parties text[];
source_4_present boolean := false;
source_fact_16_exists boolean := false;
source_fact_35_present boolean := false; source_fact_35_project text; source_fact_35_owner text; source_fact_35_parties text[];
source_5_present boolean := false;
source_fact_4_exists boolean := false;
source_fact_23_present boolean := false; source_fact_23_project text; source_fact_23_owner text; source_fact_23_parties text[];
source_6_present boolean := false;
source_fact_5_exists boolean := false;
source_fact_24_present boolean := false; source_fact_24_project text; source_fact_24_owner text; source_fact_24_parties text[];
source_7_present boolean := false;
source_fact_8_exists boolean := false;
source_fact_27_present boolean := false; source_fact_27_project text; source_fact_27_owner text; source_fact_27_parties text[];
source_8_present boolean := false;
source_fact_9_exists boolean := false;
source_fact_28_present boolean := false; source_fact_28_project text; source_fact_28_owner text; source_fact_28_parties text[];
source_9_present boolean := false;
source_fact_6_exists boolean := false;
source_fact_25_present boolean := false; source_fact_25_project text; source_fact_25_owner text; source_fact_25_parties text[];
source_10_present boolean := false;
source_fact_7_exists boolean := false;
source_fact_26_present boolean := false; source_fact_26_project text; source_fact_26_owner text; source_fact_26_parties text[];
source_11_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_21_required boolean := false; source_fact_21_parties text[] := '{}'::text[];
source_fact_31_present boolean := false; source_fact_31_project text; source_fact_31_owner text; source_fact_31_parties text[];
source_12_present boolean := false;
source_fact_13_exists boolean := false;
source_fact_32_present boolean := false; source_fact_32_project text; source_fact_32_owner text; source_fact_32_parties text[];
source_13_present boolean := false;
source_fact_14_exists boolean := false;
source_fact_33_present boolean := false; source_fact_33_project text; source_fact_33_owner text; source_fact_33_parties text[];
source_14_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_19_required boolean := false; source_fact_19_parties text[] := '{}'::text[];
source_fact_29_present boolean := false; source_fact_29_project text; source_fact_29_owner text; source_fact_29_parties text[];
source_15_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_20_required boolean := false; source_fact_20_parties text[] := '{}'::text[];
source_fact_30_present boolean := false; source_fact_30_project text; source_fact_30_owner text; source_fact_30_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) and (t.kind = 'session' and t.id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.id));
  end if;
end if;
t := new;
t := new;
if true then
if (t.kind = 'project') and (t.id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.id) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_34.present, false), source_home_34.project, source_home_34.owner, source_home_34.parties into source_0_present, source_fact_15_exists, source_fact_34_present, source_fact_34_project, source_fact_34_owner, source_fact_34_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_34 on true;
end if;
end if;
if true then
if (t.project_key) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project_key) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_36.present, false), source_home_36.project, source_home_36.owner, source_home_36.parties into source_1_present, source_fact_17_exists, source_fact_36_present, source_fact_36_project, source_fact_36_owner, source_fact_36_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_36 on true;
end if;
end if;
if true then
if (t.kind = 'role') then
  with source_rows as materialized (select p.key from public.projects p where (p.key = upper(substring(t.id from '^legion-([a-z][a-z0-9]{1,9})-.'))) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_37.present, false), source_home_37.project, source_home_37.owner, source_home_37.parties into source_2_present, source_fact_18_exists, source_fact_37_present, source_fact_37_project, source_fact_37_owner, source_fact_37_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_37 on true;
end if;
end if;
if true then
if (t.kind = 'issue') and (t.id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.id) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_22.present, false), source_home_22.project, source_home_22.owner, source_home_22.parties into source_3_present, source_fact_3_exists, source_fact_22_present, source_fact_22_project, source_fact_22_owner, source_fact_22_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_22 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'session') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.agent_sessions p where (p.id = t.id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), coalesce(source_home_35.present, false), source_home_35.project, source_home_35.owner, source_home_35.parties into source_4_present, source_fact_16_exists, source_fact_35_present, source_fact_35_project, source_fact_35_owner, source_fact_35_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_35 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.id or p.id::text = t.id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.id or p.id::text = t.id)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_23.present, false), source_home_23.project, source_home_23.owner, source_home_23.parties into source_5_present, source_fact_4_exists, source_fact_23_present, source_fact_23_project, source_fact_23_owner, source_fact_23_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_23 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_24.present, false), source_home_24.project, source_home_24.owner, source_home_24.parties into source_6_present, source_fact_5_exists, source_fact_24_present, source_fact_24_project, source_fact_24_owner, source_fact_24_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_24 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'ask') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.asks p where (p.id::text = t.id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_27.present, false), source_home_27.project, source_home_27.owner, source_home_27.parties into source_7_present, source_fact_8_exists, source_fact_27_present, source_fact_27_project, source_fact_27_owner, source_fact_27_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_27 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_28.present, false), source_home_28.project, source_home_28.owner, source_home_28.parties into source_8_present, source_fact_9_exists, source_fact_28_present, source_fact_28_project, source_fact_28_owner, source_fact_28_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_28 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'comment') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.comments p where (p.id::text = t.id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_25.present, false), source_home_25.project, source_home_25.owner, source_home_25.parties into source_9_present, source_fact_6_exists, source_fact_25_present, source_fact_25_project, source_fact_25_owner, source_fact_25_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_25 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_26.present, false), source_home_26.project, source_home_26.owner, source_home_26.parties into source_10_present, source_fact_7_exists, source_fact_26_present, source_fact_26_project, source_fact_26_owner, source_fact_26_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_26 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'result') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.check_results p where (p.id::text = t.id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_31.present, false), source_home_31.project, source_home_31.owner, source_home_31.parties into source_11_present, source_fact_2_values, source_fact_12_exists, source_fact_21_required, source_fact_21_parties, source_fact_31_present, source_fact_31_project, source_fact_31_owner, source_fact_31_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_31 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_32.present, false), source_home_32.project, source_home_32.owner, source_home_32.parties into source_12_present, source_fact_13_exists, source_fact_32_present, source_fact_32_project, source_fact_32_owner, source_fact_32_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_32 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'handoff') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.handoffs p where (p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_33.present, false), source_home_33.project, source_home_33.owner, source_home_33.parties into source_13_present, source_fact_14_exists, source_fact_33_present, source_fact_33_project, source_fact_33_owner, source_fact_33_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_33 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'message') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.messages p where (p.id::text = t.id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_29.present, false), source_home_29.project, source_home_29.owner, source_home_29.parties into source_14_present, source_fact_0_values, source_fact_10_exists, source_fact_19_required, source_fact_19_parties, source_fact_29_present, source_fact_29_project, source_fact_29_owner, source_fact_29_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_29 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_30.present, false), source_home_30.project, source_home_30.owner, source_home_30.parties into source_15_present, source_fact_1_values, source_fact_11_exists, source_fact_20_required, source_fact_20_parties, source_fact_30_present, source_fact_30_project, source_fact_30_owner, source_fact_30_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_30 on true;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_subject_parties, case when not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_22_project)::text as project, (source_fact_22_owner)::text as owner, (source_fact_22_parties)::text[] as parties where source_fact_22_present union all select 1 as place, (source_fact_23_project)::text as project, (source_fact_23_owner)::text as owner, (source_fact_23_parties)::text[] as parties where source_fact_23_present union all select 2 as place, (source_fact_24_project)::text as project, (source_fact_24_owner)::text as owner, (source_fact_24_parties)::text[] as parties where source_fact_24_present union all select 3 as place, (source_fact_25_project)::text as project, (source_fact_25_owner)::text as owner, (source_fact_25_parties)::text[] as parties where source_fact_25_present union all select 4 as place, (source_fact_26_project)::text as project, (source_fact_26_owner)::text as owner, (source_fact_26_parties)::text[] as parties where source_fact_26_present union all select 5 as place, (source_fact_27_project)::text as project, (source_fact_27_owner)::text as owner, (source_fact_27_parties)::text[] as parties where source_fact_27_present union all select 6 as place, (source_fact_28_project)::text as project, (source_fact_28_owner)::text as owner, (source_fact_28_parties)::text[] as parties where source_fact_28_present union all select 7 as place, (source_fact_29_project)::text as project, (source_fact_29_owner)::text as owner, (source_fact_29_parties)::text[] as parties where source_fact_29_present union all select 8 as place, (source_fact_30_project)::text as project, (source_fact_30_owner)::text as owner, (source_fact_30_parties)::text[] as parties where source_fact_30_present union all select 9 as place, (source_fact_31_project)::text as project, (source_fact_31_owner)::text as owner, (source_fact_31_parties)::text[] as parties where source_fact_31_present union all select 10 as place, (source_fact_32_project)::text as project, (source_fact_32_owner)::text as owner, (source_fact_32_parties)::text[] as parties where source_fact_32_present union all select 11 as place, (source_fact_33_project)::text as project, (source_fact_33_owner)::text as owner, (source_fact_33_parties)::text[] as parties where source_fact_33_present union all select 12 as place, (source_fact_34_project)::text as project, (source_fact_34_owner)::text as owner, (source_fact_34_parties)::text[] as parties where source_fact_34_present union all select 13 as place, (source_fact_35_project)::text as project, (source_fact_35_owner)::text as owner, (source_fact_35_parties)::text[] as parties where source_fact_35_present union all select 14 as place, (source_fact_36_project)::text as project, (source_fact_36_owner)::text as owner, (source_fact_36_parties)::text[] as parties where source_fact_36_present union all select 15 as place, (source_fact_37_project)::text as project, (source_fact_37_owner)::text as owner, (source_fact_37_parties)::text[] as parties where source_fact_37_present union all select 16 as place, (null::text)::text as project, (case when t.kind = 'session' then 'session:' || t.id when t.kind = 'person' then 'person:' || t.id when t.kind in ('attribute', 'supertag', 'lens_kind', 'role', 'page') then 'deployment' else case t.made_by ->> 'kind' when 'session' then 'session:' || (t.made_by ->> 'id') when 'user' then 'person:' || (t.made_by ->> 'id') else 'deployment' end end)::text as owner, (array(select distinct person from unnest(array[(case when t.kind = 'session' then 'session:' || t.id when t.kind = 'person' then 'person:' || t.id when t.kind in ('attribute', 'supertag', 'lens_kind', 'role', 'page') then 'deployment' else case t.made_by ->> 'kind' when 'session' then 'session:' || (t.made_by ->> 'id') when 'user' then 'person:' || (t.made_by ->> 'id') else 'deployment' end end)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.subject_parties := k.key_subject_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.graph_nodes_row_security_stamp() from public;
create or replace function public.graph_tuples_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare
  t public.graph_tuples%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_15_exists boolean := false;
source_2_present boolean := false;
source_fact_40_present boolean := false; source_fact_40_project text; source_fact_40_owner text; source_fact_40_parties text[];
source_3_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_fact_36_exists boolean := false;
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_16_exists boolean := false;
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_17_exists boolean := false;
source_fact_33_required boolean := false; source_fact_33_parties text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_7_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_8_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_9_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_10_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_11_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_12_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_13_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_34_required boolean := false; source_fact_34_parties text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_39_present boolean := false; source_fact_39_project text; source_fact_39_owner text; source_fact_39_parties text[];
source_16_present boolean := false;
source_fact_30_exists boolean := false;
source_fact_41_present boolean := false; source_fact_41_project text; source_fact_41_owner text; source_fact_41_parties text[];
source_17_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_38_required boolean := false; source_fact_38_parties text[] := '{}'::text[];
source_18_present boolean := false;
source_fact_31_exists boolean := false;
source_fact_42_values text[] := '{}'::text[];
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.from_kind is distinct from old.from_kind or new.from_id is distinct from old.from_id or new.to_kind is distinct from old.to_kind or new.to_id is distinct from old.to_id or new.who is distinct from old.who); copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind)) and (t.to_kind <> 'value' and t.from_kind = 'session' and t.from_id is not null and not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)) then
  perform 1 from public.agent_sessions named where named.id = t.from_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.from_id));
  end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) and (t.to_kind = 'session' and t.to_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.to_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.to_id));
  end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind)) and (t.to_kind <> 'value' and 'session' = t.from_kind and t.from_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.from_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.from_id));
  end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) and ('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and t.to_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.to_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.to_id));
  end if;
end if;
t := new;
t := new;
if true then
if (t.to_kind = 'project') and (t.to_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_12_values, source_fact_27_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') and (t.to_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_15_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind <> 'value') and (t.from_kind = 'session') and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.from_id) and (not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.from_id) and (not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_40.present, false), source_home_40.project, source_home_40.owner, source_home_40.parties into source_2_present, source_fact_40_present, source_fact_40_project, source_fact_40_owner, source_fact_40_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_40 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_13_values, source_fact_28_exists, source_fact_36_exists, source_fact_37_required, source_fact_37_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_1_values, source_fact_16_exists, source_fact_32_required, source_fact_32_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_5_present, source_fact_2_values, source_fact_17_exists, source_fact_33_required, source_fact_33_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_6_present, source_fact_5_values, source_fact_20_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_7_present, source_fact_6_values, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_8_present, source_fact_3_values, source_fact_18_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_9_present, source_fact_4_values, source_fact_19_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null) into source_10_present, source_fact_9_values, source_fact_24_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_10_values, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_12_present, source_fact_11_values, source_fact_26_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_7_values, source_fact_22_exists, source_fact_34_required, source_fact_34_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_14_present, source_fact_8_values, source_fact_23_exists, source_fact_35_required, source_fact_35_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind <> 'value') and (t.from_kind) is not null and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_39.present, false), source_home_39.project, source_home_39.owner, source_home_39.parties into source_15_present, source_fact_39_present, source_fact_39_project, source_fact_39_owner, source_fact_39_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.subject_parties)::text[] as parties from source_rows p order by project limit 1) source_home_39 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.to_kind = 'value') and (t.from_kind) is not null and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), coalesce(source_home_41.present, false), source_home_41.project, source_home_41.owner, source_home_41.parties into source_16_present, source_fact_30_exists, source_fact_41_present, source_fact_41_project, source_fact_41_owner, source_fact_41_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.subject_parties)::text[] as parties from source_rows p order by project limit 1) source_home_41 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_17_present, source_fact_14_values, source_fact_29_exists, source_fact_38_required, source_fact_38_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.from_kind) is not null and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_18_present, source_fact_31_exists, source_fact_42_values, source_fact_43_required, source_fact_43_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_42_values) as project) copied where project is not null and project <> '' order by project);
  if not (not source_fact_30_exists and not source_fact_31_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select source_fact_43_parties as parties where source_fact_43_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_43_parties as parties where source_fact_43_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_43_parties as parties where source_fact_43_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_30_exists and not source_fact_31_exists)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_36_exists union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_36_exists union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_36_exists union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_39_project)::text as project, (source_fact_39_owner)::text as owner, (source_fact_39_parties)::text[] as parties where source_fact_39_present union all select 1 as place, (source_fact_40_project)::text as project, (source_fact_40_owner)::text as owner, (source_fact_40_parties)::text[] as parties where source_fact_40_present union all select 2 as place, (source_fact_41_project)::text as project, (source_fact_41_owner)::text as owner, (source_fact_41_parties)::text[] as parties where source_fact_41_present union all select 3 as place, (null::text)::text as project, (case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_30_exists and not source_fact_31_exists)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_42_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_36_exists union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_43_parties as parties where source_fact_43_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_36_exists union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_43_parties as parties where source_fact_43_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_36_exists union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_43_parties as parties where source_fact_43_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_39_project)::text as project, (source_fact_39_owner)::text as owner, (source_fact_39_parties)::text[] as parties where source_fact_39_present union all select 1 as place, (source_fact_40_project)::text as project, (source_fact_40_owner)::text as owner, (source_fact_40_parties)::text[] as parties where source_fact_40_present union all select 2 as place, (source_fact_41_project)::text as project, (source_fact_41_owner)::text as owner, (source_fact_41_parties)::text[] as parties where source_fact_41_present union all select 3 as place, (null::text)::text as project, (case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_30_exists and not source_fact_31_exists)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_36_exists union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_36_exists union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_36_exists union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_39_project)::text as project, (source_fact_39_owner)::text as owner, (source_fact_39_parties)::text[] as parties where source_fact_39_present union all select 1 as place, (source_fact_40_project)::text as project, (source_fact_40_owner)::text as owner, (source_fact_40_parties)::text[] as parties where source_fact_40_present union all select 2 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 3 as place, (null::text)::text as project, (case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties ) homes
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
revoke all on function public.graph_tuples_row_security_stamp() from public;
create or replace function public.issue_resolved_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare
  t public.issue_resolved%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
t := new;
if true then
if (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.issue_resolved_row_security_stamp() from public;
create or replace function public.merge_bot_outcomes_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_bot_outcomes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.merge_bot_outcomes_row_security_stamp() from public;
create or replace function public.merge_bot_pull_request_claims_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_bot_pull_request_claims%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if true then
if (t.body_issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.body_issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_1_values, source_fact_3_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_0_values, source_fact_2_exists, source_fact_4_required, source_fact_4_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.merge_bot_pull_request_claims_row_security_stamp() from public;
create or replace function public.merge_bot_staging_left_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_bot_staging_left%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if true then
if (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_1_values, source_fact_3_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_0_values, source_fact_2_exists, source_fact_4_required, source_fact_4_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.merge_bot_staging_left_row_security_stamp() from public;
create or replace function public.merge_bot_tells_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_bot_tells%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.merge_bot_tells_row_security_stamp() from public;
create or replace function public.merge_bot_tree_checks_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_bot_tree_checks%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_2_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.merge_bot_tree_checks_row_security_stamp() from public;
create or replace function public.merge_window_events_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_window_events%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.merge_window_events_row_security_stamp() from public;
create or replace function public.merge_window_label_writes_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_window_label_writes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.merge_window_label_writes_row_security_stamp() from public;
create or replace function public.merge_window_stack_lending_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_window_stack_lending%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if true then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key in (t.lower_issue, t.lender_issue)) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_0_values, source_fact_1_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.merge_window_stack_lending_row_security_stamp() from public;
create or replace function public.message_block_refs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare
  t public.message_block_refs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_15_exists boolean := false;
source_2_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_fact_34_exists boolean := false;
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_16_exists boolean := false;
source_fact_30_required boolean := false; source_fact_30_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_17_exists boolean := false;
source_fact_31_required boolean := false; source_fact_31_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_6_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_7_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_8_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_9_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_10_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_11_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_12_present boolean := false;
source_fact_37_present boolean := false; source_fact_37_project text; source_fact_37_owner text; source_fact_37_parties text[];
source_13_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_33_required boolean := false; source_fact_33_parties text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_key is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) and (t.to_kind = 'session' and t.to_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.to_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.to_id));
  end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) and ('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and t.to_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.to_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.to_id));
  end if;
end if;
t := new;
t := new;
if true then
if (t.to_kind = 'project') and (t.to_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_12_values, source_fact_27_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') and (t.to_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_15_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_13_values, source_fact_28_exists, source_fact_34_exists, source_fact_35_required, source_fact_35_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_values, source_fact_16_exists, source_fact_30_required, source_fact_30_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_2_values, source_fact_17_exists, source_fact_31_required, source_fact_31_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_5_present, source_fact_5_values, source_fact_20_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_6_present, source_fact_6_values, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_7_present, source_fact_3_values, source_fact_18_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_8_present, source_fact_4_values, source_fact_19_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null) into source_9_present, source_fact_9_values, source_fact_24_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_10_present, source_fact_10_values, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_11_values, source_fact_26_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id)) then
if (t.message_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) then
    perform 1 from public.messages p where (p.id = t.message_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.messages p where (p.id = t.message_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_37.present, false), source_home_37.project, source_home_37.owner, source_home_37.parties into source_12_present, source_fact_37_present, source_fact_37_project, source_fact_37_owner, source_fact_37_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_37 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_7_values, source_fact_22_exists, source_fact_32_required, source_fact_32_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_14_present, source_fact_8_values, source_fact_23_exists, source_fact_33_required, source_fact_33_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_15_present, source_fact_14_values, source_fact_29_exists, source_fact_36_required, source_fact_36_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_34_exists union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_34_exists union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_34_exists union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_37_project)::text as project, (source_fact_37_owner)::text as owner, (source_fact_37_parties)::text[] as parties where source_fact_37_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_key := k.key_target_project_key;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.message_block_refs_row_security_stamp() from public;
create or replace function public.priority_members_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare
  t public.priority_members%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
t := new;
if true then
if (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.priority_members_row_security_stamp() from public;
create or replace function public.priority_nodes_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare
  t public.priority_nodes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.priority_nodes_row_security_stamp() from public;
create or replace function public.priority_tuples_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare
  t public.priority_tuples%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_5_present boolean := false; source_fact_5_project text; source_fact_5_owner text; source_fact_5_parties text[];
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_2_present boolean := false;
source_fact_6_present boolean := false; source_fact_6_project text; source_fact_6_owner text; source_fact_6_parties text[];
source_3_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if true then
if (t.from_kind = 'issue') and (t.from_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.from_id) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_5.present, false), source_home_5.project, source_home_5.owner, source_home_5.parties into source_0_present, source_fact_5_present, source_fact_5_project, source_fact_5_owner, source_fact_5_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_5 on true;
end if;
end if;
if true then
if (t.to_kind = 'issue') and (t.to_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_2_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind) is not null and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    perform 1 from public.priority_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.priority_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_6.present, false), source_home_6.project, source_home_6.owner, source_home_6.parties into source_2_present, source_fact_6_present, source_fact_6_project, source_fact_6_owner, source_fact_6_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_6 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind) is not null and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.priority_nodes p where (p.kind = t.to_kind) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.priority_nodes p where (p.kind = t.to_kind) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_values, source_fact_3_exists, source_fact_4_required, source_fact_4_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present union all select 1 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present union all select 2 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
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
revoke all on function public.priority_tuples_row_security_stamp() from public;
create or replace function public.pull_request_attribution_moves_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_attribution_moves%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if true then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key in (t.from_key, t.to_key)) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_0_values, source_fact_1_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.pull_request_attribution_moves_row_security_stamp() from public;
create or replace function public.pull_request_event_window_checks_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_event_window_checks%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.pull_request_event_window_checks_row_security_stamp() from public;
create or replace function public.pull_request_former_heads_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_former_heads%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.pull_request_former_heads_row_security_stamp() from public;
create or replace function public.pull_request_heads_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_heads%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if true then
if (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_0_values, source_fact_1_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.pull_request_heads_row_security_stamp() from public;
create or replace function public.pull_request_link_reads_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_link_reads%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.pull_request_link_reads_row_security_stamp() from public;
create or replace function public.pull_request_reads_owed_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_reads_owed%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.pull_request_reads_owed_row_security_stamp() from public;
create or replace function public.pull_request_reviews_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_reviews%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.pull_request_reviews_row_security_stamp() from public;
create or replace function public.pull_request_window_checks_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_window_checks%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.pull_request_window_checks_row_security_stamp() from public;
create or replace function public.pull_request_window_facts_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_window_facts%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.pull_request_window_facts_row_security_stamp() from public;
create or replace function public.pull_request_window_files_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_window_files%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.target_owner_required, p.target_parties, p.target_project_keys from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.pull_request_window_files_row_security_stamp() from public;
create or replace function public.refs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare
  t public.refs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_49_present boolean := false; source_fact_49_project text; source_fact_49_owner text; source_fact_49_parties text[];
source_1_present boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_2_present boolean := false;
source_fact_37_present boolean := false; source_fact_37_project text; source_fact_37_owner text; source_fact_37_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_15_exists boolean := false;
source_4_present boolean := false;
source_fact_50_present boolean := false; source_fact_50_project text; source_fact_50_owner text; source_fact_50_parties text[];
source_5_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_fact_34_exists boolean := false;
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_38_present boolean := false; source_fact_38_project text; source_fact_38_owner text; source_fact_38_parties text[];
source_7_present boolean := false;
source_fact_39_present boolean := false; source_fact_39_project text; source_fact_39_owner text; source_fact_39_parties text[];
source_8_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_16_exists boolean := false;
source_fact_30_required boolean := false; source_fact_30_parties text[] := '{}'::text[];
source_9_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_17_exists boolean := false;
source_fact_31_required boolean := false; source_fact_31_parties text[] := '{}'::text[];
source_10_present boolean := false;
source_fact_42_present boolean := false; source_fact_42_project text; source_fact_42_owner text; source_fact_42_parties text[];
source_11_present boolean := false;
source_fact_43_present boolean := false; source_fact_43_project text; source_fact_43_owner text; source_fact_43_parties text[];
source_12_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_13_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_14_present boolean := false;
source_fact_40_present boolean := false; source_fact_40_project text; source_fact_40_owner text; source_fact_40_parties text[];
source_15_present boolean := false;
source_fact_41_present boolean := false; source_fact_41_project text; source_fact_41_owner text; source_fact_41_parties text[];
source_16_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_17_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_18_present boolean := false;
source_fact_46_present boolean := false; source_fact_46_project text; source_fact_46_owner text; source_fact_46_parties text[];
source_19_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_20_present boolean := false;
source_fact_47_present boolean := false; source_fact_47_project text; source_fact_47_owner text; source_fact_47_parties text[];
source_21_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_22_present boolean := false;
source_fact_48_present boolean := false; source_fact_48_project text; source_fact_48_owner text; source_fact_48_parties text[];
source_23_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_24_present boolean := false;
source_fact_44_present boolean := false; source_fact_44_project text; source_fact_44_owner text; source_fact_44_parties text[];
source_25_present boolean := false;
source_fact_45_present boolean := false; source_fact_45_project text; source_fact_45_owner text; source_fact_45_parties text[];
source_26_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_27_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_33_required boolean := false; source_fact_33_parties text[] := '{}'::text[];
source_28_present boolean := false;
source_fact_51_present boolean := false; source_fact_51_project text; source_fact_51_owner text; source_fact_51_parties text[];
source_29_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) and (t.from_kind = 'session' and t.from_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.from_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.from_id));
  end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) and (t.to_kind = 'session' and t.to_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.to_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.to_id));
  end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) and ('session' = case t.from_kind when 'lens_block' then 'block' else t.from_kind end and t.from_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.from_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.from_id));
  end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) and ('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and t.to_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.to_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.to_id));
  end if;
end if;
t := new;
t := new;
if true then
if (t.from_kind = 'project') and (t.from_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.from_id) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_49.present, false), source_home_49.project, source_home_49.owner, source_home_49.parties into source_0_present, source_fact_49_present, source_fact_49_project, source_fact_49_owner, source_fact_49_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_49 on true;
end if;
end if;
if true then
if (t.to_kind = 'project') and (t.to_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_1_present, source_fact_12_values, source_fact_27_exists;
end if;
end if;
if true then
if (t.from_kind = 'issue') and (t.from_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.from_id) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_37.present, false), source_home_37.project, source_home_37.owner, source_home_37.parties into source_2_present, source_fact_37_present, source_fact_37_project, source_fact_37_owner, source_fact_37_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_37 on true;
end if;
end if;
if true then
if (t.to_kind = 'issue') and (t.to_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_3_present, source_fact_0_values, source_fact_15_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind = 'session') and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.from_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.from_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_50.present, false), source_home_50.project, source_home_50.owner, source_home_50.parties into source_4_present, source_fact_50_present, source_fact_50_project, source_fact_50_owner, source_fact_50_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_50 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_5_present, source_fact_13_values, source_fact_28_exists, source_fact_34_exists, source_fact_35_required, source_fact_35_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.from_id or p.id::text = t.from_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.from_id or p.id::text = t.from_id)) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_38.present, false), source_home_38.project, source_home_38.owner, source_home_38.parties into source_6_present, source_fact_38_present, source_fact_38_project, source_fact_38_owner, source_fact_38_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_38 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.from_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.from_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_39.present, false), source_home_39.project, source_home_39.owner, source_home_39.parties into source_7_present, source_fact_39_present, source_fact_39_project, source_fact_39_owner, source_fact_39_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_39 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_8_present, source_fact_1_values, source_fact_16_exists, source_fact_30_required, source_fact_30_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_9_present, source_fact_2_values, source_fact_17_exists, source_fact_31_required, source_fact_31_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind = 'ask') and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    perform 1 from public.asks p where (p.id::text = t.from_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.from_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_42.present, false), source_home_42.project, source_home_42.owner, source_home_42.parties into source_10_present, source_fact_42_present, source_fact_42_project, source_fact_42_owner, source_fact_42_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_42 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_43.present, false), source_home_43.project, source_home_43.owner, source_home_43.parties into source_11_present, source_fact_43_present, source_fact_43_project, source_fact_43_owner, source_fact_43_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_43 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_12_present, source_fact_5_values, source_fact_20_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_13_present, source_fact_6_values, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind = 'comment') and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    perform 1 from public.comments p where (p.id::text = t.from_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.from_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_40.present, false), source_home_40.project, source_home_40.owner, source_home_40.parties into source_14_present, source_fact_40_present, source_fact_40_project, source_fact_40_owner, source_fact_40_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_40 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_41.present, false), source_home_41.project, source_home_41.owner, source_home_41.parties into source_15_present, source_fact_41_present, source_fact_41_project, source_fact_41_owner, source_fact_41_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_41 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_16_present, source_fact_3_values, source_fact_18_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_17_present, source_fact_4_values, source_fact_19_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind = 'result') and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    perform 1 from public.check_results p where (p.id::text = t.from_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.check_results p where (p.id::text = t.from_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_46.present, false), source_home_46.project, source_home_46.owner, source_home_46.parties into source_18_present, source_fact_46_present, source_fact_46_project, source_fact_46_owner, source_fact_46_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_46 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null) into source_19_present, source_fact_9_values, source_fact_24_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.from_id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.from_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_47.present, false), source_home_47.project, source_home_47.owner, source_home_47.parties into source_20_present, source_fact_47_present, source_fact_47_project, source_fact_47_owner, source_fact_47_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_47 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_21_present, source_fact_10_values, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind = 'handoff') and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.from_id) and (p.id = (case when (t.from_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.from_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.from_id) and (p.id = (case when (t.from_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.from_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_48.present, false), source_home_48.project, source_home_48.owner, source_home_48.parties into source_22_present, source_fact_48_present, source_fact_48_project, source_fact_48_owner, source_fact_48_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_48 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_23_present, source_fact_11_values, source_fact_26_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind = 'message') and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    perform 1 from public.messages p where (p.id::text = t.from_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.messages p where (p.id::text = t.from_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_44.present, false), source_home_44.project, source_home_44.owner, source_home_44.parties into source_24_present, source_fact_44_present, source_fact_44_project, source_fact_44_owner, source_fact_44_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_44 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.messages p where (p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_45.present, false), source_home_45.project, source_home_45.owner, source_home_45.parties into source_25_present, source_fact_45_present, source_fact_45_project, source_fact_45_owner, source_fact_45_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_45 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_26_present, source_fact_7_values, source_fact_22_exists, source_fact_32_required, source_fact_32_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_27_present, source_fact_8_values, source_fact_23_exists, source_fact_33_required, source_fact_33_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.from_kind when 'lens_block' then 'block' else t.from_kind end) and (p.id = t.from_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project from public.graph_nodes p where (p.kind = case t.from_kind when 'lens_block' then 'block' else t.from_kind end) and (p.id = t.from_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_51.present, false), source_home_51.project, source_home_51.owner, source_home_51.parties into source_28_present, source_fact_51_present, source_fact_51_project, source_fact_51_owner, source_fact_51_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.subject_parties)::text[] as parties from source_rows p order by project limit 1) source_home_51 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_29_present, source_fact_14_values, source_fact_29_exists, source_fact_36_required, source_fact_36_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_34_exists union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_34_exists union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_34_exists union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_37_project)::text as project, (source_fact_37_owner)::text as owner, (source_fact_37_parties)::text[] as parties where source_fact_37_present union all select 1 as place, (source_fact_38_project)::text as project, (source_fact_38_owner)::text as owner, (source_fact_38_parties)::text[] as parties where source_fact_38_present union all select 2 as place, (source_fact_39_project)::text as project, (source_fact_39_owner)::text as owner, (source_fact_39_parties)::text[] as parties where source_fact_39_present union all select 3 as place, (source_fact_40_project)::text as project, (source_fact_40_owner)::text as owner, (source_fact_40_parties)::text[] as parties where source_fact_40_present union all select 4 as place, (source_fact_41_project)::text as project, (source_fact_41_owner)::text as owner, (source_fact_41_parties)::text[] as parties where source_fact_41_present union all select 5 as place, (source_fact_42_project)::text as project, (source_fact_42_owner)::text as owner, (source_fact_42_parties)::text[] as parties where source_fact_42_present union all select 6 as place, (source_fact_43_project)::text as project, (source_fact_43_owner)::text as owner, (source_fact_43_parties)::text[] as parties where source_fact_43_present union all select 7 as place, (source_fact_44_project)::text as project, (source_fact_44_owner)::text as owner, (source_fact_44_parties)::text[] as parties where source_fact_44_present union all select 8 as place, (source_fact_45_project)::text as project, (source_fact_45_owner)::text as owner, (source_fact_45_parties)::text[] as parties where source_fact_45_present union all select 9 as place, (source_fact_46_project)::text as project, (source_fact_46_owner)::text as owner, (source_fact_46_parties)::text[] as parties where source_fact_46_present union all select 10 as place, (source_fact_47_project)::text as project, (source_fact_47_owner)::text as owner, (source_fact_47_parties)::text[] as parties where source_fact_47_present union all select 11 as place, (source_fact_48_project)::text as project, (source_fact_48_owner)::text as owner, (source_fact_48_parties)::text[] as parties where source_fact_48_present union all select 12 as place, (source_fact_49_project)::text as project, (source_fact_49_owner)::text as owner, (source_fact_49_parties)::text[] as parties where source_fact_49_present union all select 13 as place, (source_fact_50_project)::text as project, (source_fact_50_owner)::text as owner, (source_fact_50_parties)::text[] as parties where source_fact_50_present union all select 14 as place, (source_fact_51_project)::text as project, (source_fact_51_owner)::text as owner, (source_fact_51_parties)::text[] as parties where source_fact_51_present union all select 15 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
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
revoke all on function public.refs_row_security_stamp() from public;
create or replace function public.workflow_nodes_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare
  t public.workflow_nodes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.id is distinct from old.id or new.kind is distinct from old.kind or new.made_by is distinct from old.made_by or new.writer_origin is distinct from old.writer_origin or new.writer_person is distinct from old.writer_person or new.writer_project is distinct from old.writer_project or new.writer_recorded is distinct from old.writer_recorded); copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if tg_op = 'INSERT' or replacing then
  new.writer_origin := null;
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.made_by)->>'project';
    new.writer_person := case when (t.made_by)->>'kind' = 'user' then (t.made_by)->>'id' end;
    new.writer_recorded := false;
  end if;
else
  new.writer_origin := old.writer_origin;
end if;
t := new;
if tg_op = 'INSERT' or replacing or was_unfilled or new.writer_project_known is null then
  select * into recorded_writer from public.dispatch_writer_keys((t.made_by)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.made_by ->> 'kind' when 'session' then 'session:' || (t.made_by ->> 'id') when 'user' then 'person:' || (t.made_by ->> 'id') else 'deployment' end)::text, (null::text)::text, t.writer_origin);
end if;
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := recorded_writer.writer_project;
  new.writer_project_known := recorded_writer.writer_project_known;
  new.recipient_project := recorded_writer.recipient_project;
end if;
t := new;
if true then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = (select newest.to_id from public.workflow_tuples newest where newest.from_kind = t.kind and newest.from_id = t.id and newest.kind = 'part_of' and newest.to_kind = 'issue' order by newest.seq desc limit 1)) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties, (case when source_fact_0_project is null and source_fact_0_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_0_project is null and source_fact_0_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_0_present union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 2 as place, (null::text)::text as project, (case t.made_by ->> 'kind' when 'session' then 'session:' || (t.made_by ->> 'id') when 'user' then 'person:' || (t.made_by ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.made_by ->> 'kind' when 'session' then 'session:' || (t.made_by ->> 'id') when 'user' then 'person:' || (t.made_by ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties, (case when source_fact_0_project is null and source_fact_0_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_0_project is null and source_fact_0_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_0_present union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (null::text)::text as project, (case t.made_by ->> 'kind' when 'session' then 'session:' || (t.made_by ->> 'id') when 'user' then 'person:' || (t.made_by ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.made_by ->> 'kind' when 'session' then 'session:' || (t.made_by ->> 'id') when 'user' then 'person:' || (t.made_by ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
return new;
end
$$;
revoke all on function public.workflow_nodes_row_security_stamp() from public;
create or replace function public.workflow_tuples_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare
  t public.workflow_tuples%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_2_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_30_exists boolean := false;
source_fact_37_exists boolean := false;
source_fact_38_required boolean := false; source_fact_38_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_fact_33_required boolean := false; source_fact_33_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_fact_34_required boolean := false; source_fact_34_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_6_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_7_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_8_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_9_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_10_present boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_11_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_17_exists boolean := false;
source_12_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_13_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_40_present boolean := false; source_fact_40_project text; source_fact_40_owner text; source_fact_40_parties text[];
source_15_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_16_exists boolean := false;
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_16_present boolean := false;
source_fact_15_values text[] := '{}'::text[];
source_fact_31_exists boolean := false;
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) and (t.to_kind = 'session' and t.to_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.to_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.to_id));
  end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) and ('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and t.to_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.to_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.to_id));
  end if;
end if;
t := new;
t := new;
if true then
if (t.to_kind = 'project') and (t.to_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_13_values, source_fact_29_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') and (t.to_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_2_values, source_fact_18_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_14_values, source_fact_30_exists, source_fact_37_exists, source_fact_38_required, source_fact_38_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_3_values, source_fact_19_exists, source_fact_33_required, source_fact_33_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_4_values, source_fact_20_exists, source_fact_34_required, source_fact_34_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_5_present, source_fact_7_values, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_6_present, source_fact_8_values, source_fact_24_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_7_present, source_fact_5_values, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_8_present, source_fact_6_values, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null) into source_9_present, source_fact_11_values, source_fact_27_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_10_present, source_fact_12_values, source_fact_28_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_1_values, source_fact_17_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_12_present, source_fact_9_values, source_fact_25_exists, source_fact_35_required, source_fact_35_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_10_values, source_fact_26_exists, source_fact_36_required, source_fact_36_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind) is not null and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    perform 1 from public.workflow_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.workflow_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_40.present, false), source_home_40.project, source_home_40.owner, source_home_40.parties into source_14_present, source_fact_40_present, source_fact_40_project, source_fact_40_owner, source_fact_40_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_40 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind) is not null and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.workflow_nodes p where (p.kind = t.to_kind) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.workflow_nodes p where (p.kind = t.to_kind) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_15_present, source_fact_0_values, source_fact_16_exists, source_fact_32_required, source_fact_32_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_16_present, source_fact_15_values, source_fact_31_exists, source_fact_39_required, source_fact_39_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_17_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_37_exists union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_37_exists union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_37_exists union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_40_project)::text as project, (source_fact_40_owner)::text as owner, (source_fact_40_parties)::text[] as parties where source_fact_40_present union all select 1 as place, (null::text)::text as project, (case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties ) homes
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
revoke all on function public.workflow_tuples_row_security_stamp() from public;
create or replace function public.write_suggestions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.write_suggestions%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_1_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_31_exists boolean := false;
source_2_present boolean := false;
source_fact_41_present boolean := false; source_fact_41_project text; source_fact_41_owner text; source_fact_41_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_17_exists boolean := false;
source_4_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_5_present boolean := false;
source_fact_15_values text[] := '{}'::text[];
source_fact_32_exists boolean := false;
source_fact_38_exists boolean := false;
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_42_present boolean := false; source_fact_42_project text; source_fact_42_owner text; source_fact_42_parties text[];
source_7_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_fact_34_required boolean := false; source_fact_34_parties text[] := '{}'::text[];
source_8_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_9_present boolean := false;
source_fact_43_present boolean := false; source_fact_43_project text; source_fact_43_owner text; source_fact_43_parties text[];
source_10_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_11_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_12_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_13_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_14_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_15_present boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_16_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_30_exists boolean := false;
source_17_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_18_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_19_present boolean := false;
source_fact_16_values text[] := '{}'::text[];
source_fact_33_exists boolean := false;
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) and (t.suggested_kind = 'session' and t.suggested_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.suggested_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.suggested_id));
  end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) and ('session' = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end and t.suggested_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.suggested_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.suggested_id));
  end if;
end if;
t := new;
t := new;
if true then
if (t.suggested_project_key) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.suggested_project_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_1_values, source_fact_18_exists;
end if;
end if;
if true then
if (t.suggested_kind = 'project') and (t.suggested_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.suggested_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_1_present, source_fact_14_values, source_fact_31_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.source_issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.source_issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.source_issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_41.present, false), source_home_41.project, source_home_41.owner, source_home_41.parties into source_2_present, source_fact_41_present, source_fact_41_project, source_fact_41_owner, source_fact_41_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_41 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.source_issue_key is not null) and not source_2_present then
  raise exception 'the named parent of write_suggestions is missing' using errcode = 'foreign_key_violation';
end if;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.suggested_issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.suggested_issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.suggested_issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_3_present, source_fact_0_values, source_fact_17_exists;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.suggested_issue_key is not null) and not source_3_present then
  raise exception 'the named parent of write_suggestions is missing' using errcode = 'foreign_key_violation';
end if;
if true then
if (t.suggested_kind = 'issue') and (t.suggested_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.suggested_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_4_present, source_fact_2_values, source_fact_19_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'session') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.suggested_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.suggested_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_5_present, source_fact_15_values, source_fact_32_exists, source_fact_38_exists, source_fact_39_required, source_fact_39_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_artifact_id is distinct from old.source_artifact_id)) then
if (t.source_artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_artifact_id is distinct from old.source_artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.source_artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.source_artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_42.present, false), source_home_42.project, source_home_42.owner, source_home_42.parties into source_6_present, source_fact_42_present, source_fact_42_project, source_fact_42_owner, source_fact_42_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_42 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.source_artifact_id is not null) and not source_6_present then
  raise exception 'the named parent of write_suggestions is missing' using errcode = 'foreign_key_violation';
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.suggested_id or p.id::text = t.suggested_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.suggested_id or p.id::text = t.suggested_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_7_present, source_fact_3_values, source_fact_20_exists, source_fact_34_required, source_fact_34_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.suggested_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.suggested_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_8_present, source_fact_4_values, source_fact_21_exists, source_fact_35_required, source_fact_35_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_ask_id is distinct from old.source_ask_id)) then
if (t.source_ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_ask_id is distinct from old.source_ask_id) then
    perform 1 from public.asks p where (p.id = t.source_ask_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.source_ask_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_43.present, false), source_home_43.project, source_home_43.owner, source_home_43.parties into source_9_present, source_fact_43_present, source_fact_43_project, source_fact_43_owner, source_fact_43_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_43 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.source_ask_id is not null) and not source_9_present then
  raise exception 'the named parent of write_suggestions is missing' using errcode = 'foreign_key_violation';
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'ask') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.asks p where (p.id::text = t.suggested_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.suggested_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_10_present, source_fact_7_values, source_fact_24_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.suggested_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_8_values, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'comment') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.comments p where (p.id::text = t.suggested_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.suggested_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_12_present, source_fact_5_values, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.suggested_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_13_present, source_fact_6_values, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'result') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.check_results p where (p.id::text = t.suggested_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_project_keys from public.check_results p where (p.id::text = t.suggested_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null) into source_14_present, source_fact_11_values, source_fact_28_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.suggested_id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.suggested_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_15_present, source_fact_12_values, source_fact_29_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'handoff') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.suggested_id) and (p.id = (case when (t.suggested_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.suggested_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.suggested_id) and (p.id = (case when (t.suggested_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.suggested_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_16_present, source_fact_13_values, source_fact_30_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'message') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.messages p where (p.id::text = t.suggested_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_project_keys from public.messages p where (p.id::text = t.suggested_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_17_present, source_fact_9_values, source_fact_26_exists, source_fact_36_required, source_fact_36_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.suggested_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_18_present, source_fact_10_values, source_fact_27_exists, source_fact_37_required, source_fact_37_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end) and (p.id = t.suggested_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end) and (p.id = t.suggested_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_19_present, source_fact_16_values, source_fact_33_exists, source_fact_40_required, source_fact_40_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_38_exists union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_38_exists union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_38_exists union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_41_project)::text as project, (source_fact_41_owner)::text as owner, (source_fact_41_parties)::text[] as parties where source_fact_41_present union all select 1 as place, (source_fact_42_project)::text as project, (source_fact_42_owner)::text as owner, (source_fact_42_parties)::text[] as parties where source_fact_42_present union all select 2 as place, (source_fact_43_project)::text as project, (source_fact_43_owner)::text as owner, (source_fact_43_parties)::text[] as parties where source_fact_43_present) homes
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
revoke all on function public.write_suggestions_row_security_stamp() from public;
create or replace function public.agent_sessions_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.events t, (select (new).*) p where (t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id')) and not ((t.subject_project is null and t.owner is null) or t.target_project_keys is null) order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (new).*) p where (t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id')) and not ((t.subject_project is null and t.owner is null) or t.target_project_keys is null);
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where ((t.from_kind = 'session' and p.id = t.from_id) or (t.to_kind = 'session' and p.id = t.to_id)) and not ((t.project_key is null and t.owner is null) or t.target_project_keys is null);
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'session' and p.id = t.to_id) and not ((t.project_key is null) or t.target_project_key is null);
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'session' and p.id = t.to_id) and not ((t.project_key is null and t.owner is null) or t.target_project_key is null);
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'session' and p.id = t.to_id) and not ((t.project_key is null) or t.target_project_key is null);
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'session' and p.id = t.to_id) and not ((t.project_key is null and t.owner is null) or t.target_project_key is null);
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where (t.kind = 'session' and p.id = t.id) and not ((t.subject_project is null and t.owner is null) or t.target_project_keys is null) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (t.kind = 'session' and p.id = t.id) and not ((t.subject_project is null and t.owner is null) or t.target_project_keys is null);
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'session' and p.id = t.to_id) and not ((t.project_key is null and t.owner is null) or t.target_project_keys is null);
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where ((t.to_kind <> 'value' and t.from_kind = 'session' and p.id = t.from_id and not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)) or (t.to_kind = 'session' and p.id = t.to_id)) and not ((t.project_key is null and t.owner is null) or t.target_project_keys is null);
update public.session_owners t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.session_id) and not (t.project_key is null and t.owner is null);
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (t.suggested_kind = 'session' and p.id = t.suggested_id) and not ((t.project_key is null and t.owner is null) or t.target_project_keys is null);
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.agent_sessions held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'events' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) then
  perform 1 from public.events t, (select (new).*) p where t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id') order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (new).*) p where t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id');
end if;
if (new.id is distinct from old.id) and (started is null or 'events' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) then
  perform 1 from public.events t, (select (old).*) p where t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id') order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (old).*) p where t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id');
end if;
if (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'session' and p.id = t.from_id) or (t.to_kind = 'session' and p.id = t.to_id);
end if;
if (new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind = 'session' and p.id = t.from_id) or (t.to_kind = 'session' and p.id = t.to_id);
end if;
if (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'session' and p.id = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'session' and p.id = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (old).*) p where t.kind = 'session' and p.id = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'session' and p.id = t.id;
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'session' and p.id = t.to_id;
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind <> 'value' and t.from_kind = 'session' and p.id = t.from_id and not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)) or (t.to_kind = 'session' and p.id = t.to_id);
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind <> 'value' and t.from_kind = 'session' and p.id = t.from_id and not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)) or (t.to_kind = 'session' and p.id = t.to_id);
end if;
if (started is null or 'session_owners' = any(started)) then
update public.session_owners t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.session_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'session_owners' = any(started)) then
update public.session_owners t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.session_id;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'session' and p.id = t.suggested_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'session' and p.id = t.suggested_id;
end if;
end if;
return null;
end
$$;
revoke all on function public.agent_sessions_row_security_propagate() from public;
create or replace function public.artifacts_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.id = any(array[p.ref_key, p.id::text]) and t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.id = any(array[p.ref_key, p.id::text]) and t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id);
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
else
  if not (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then return null; end if;
  perform 1 from public.artifacts held where held.ctid = new.ctid for update;
  if old.subject_project is null and old.owner is null and (new.subject_project is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'artifact_versions' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.artifact_versions t, (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.artifact_versions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'artifact_versions' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.artifact_versions t, (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.artifact_versions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'asks' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.asks t, (select (new).*) p where p.id = t.artifact_id order by t.id for update of t;
end if;
update public.asks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'asks' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.asks t, (select (old).*) p where p.id = t.artifact_id order by t.id for update of t;
end if;
update public.asks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'comments' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.comments t, (select (new).*) p where p.id = t.artifact_id order by t.id for update of t;
end if;
update public.comments t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comments' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.comments t, (select (old).*) p where p.id = t.artifact_id order by t.id for update of t;
end if;
update public.comments t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'check_results' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.check_results t, (select (new).*) p where p.id = t.check_artifact_id order by t.created_at, t.id for update of t;
end if;
update public.check_results t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'check_results' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.check_results t, (select (old).*) p where p.id = t.check_artifact_id order by t.created_at, t.id for update of t;
end if;
update public.check_results t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.check_artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'definitions' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.definitions t, (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.definitions t set "project" = t."project" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'definitions' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.definitions t, (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.definitions t set "project" = t."project" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_id = any(array[p.ref_key, p.id::text]) and t.from_kind in ('artifact', 'document') and (p.ref_key = t.from_id or p.id::text = t.from_id)) or (split_part(t.from_id, '#', 1) collate "C" = p.ref_key and t.from_id collate "C" >= p.ref_key and t.from_id collate "C" < p.ref_key || '$' and t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.from_id, '#', 1)) or (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_id = any(array[p.ref_key, p.id::text]) and t.from_kind in ('artifact', 'document') and (p.ref_key = t.from_id or p.id::text = t.from_id)) or (split_part(t.from_id, '#', 1) collate "C" = p.ref_key and t.from_id collate "C" >= p.ref_key and t.from_id collate "C" < p.ref_key || '$' and t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.from_id, '#', 1)) or (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.artifact_id) or (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.artifact_id) or (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'graph_nodes' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.graph_nodes t, (select (new).*) p where (t.id = any(array[p.ref_key, p.id::text]) and t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id)) or (split_part(t.id, '#', 1) collate "C" = p.ref_key and t.id collate "C" >= p.ref_key and t.id collate "C" < p.ref_key || '$' and t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.id, '#', 1)) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (t.id = any(array[p.ref_key, p.id::text]) and t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id)) or (split_part(t.id, '#', 1) collate "C" = p.ref_key and t.id collate "C" >= p.ref_key and t.id collate "C" < p.ref_key || '$' and t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.id, '#', 1));
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'graph_nodes' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.graph_nodes t, (select (old).*) p where (t.id = any(array[p.ref_key, p.id::text]) and t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id)) or (split_part(t.id, '#', 1) collate "C" = p.ref_key and t.id collate "C" >= p.ref_key and t.id collate "C" < p.ref_key || '$' and t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.id, '#', 1)) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where (t.id = any(array[p.ref_key, p.id::text]) and t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id)) or (split_part(t.id, '#', 1) collate "C" = p.ref_key and t.id collate "C" >= p.ref_key and t.id collate "C" < p.ref_key || '$' and t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.id, '#', 1));
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_id = any(array[p.ref_key, p.id::text]) and t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id)) or (split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1));
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.embeddings t, (select (new).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1);
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.embeddings t, (select (old).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1);
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'artifact_deletions' = any(started)) then
update public.artifact_deletions t set "subject_project" = t."subject_project" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'artifact_deletions' = any(started)) then
update public.artifact_deletions t set "subject_project" = t."subject_project" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'artifact_retirements' = any(started)) then
update public.artifact_retirements t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'artifact_retirements' = any(started)) then
update public.artifact_retirements t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'artifact_reviews' = any(started)) then
update public.artifact_reviews t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'artifact_reviews' = any(started)) then
update public.artifact_reviews t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'artifact_version_counts' = any(started)) then
update public.artifact_version_counts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'artifact_version_counts' = any(started)) then
update public.artifact_version_counts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'check_state_sets' = any(started)) then
update public.check_state_sets t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'check_state_sets' = any(started)) then
update public.check_state_sets t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.check_artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'check_states' = any(started)) then
update public.check_states t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'check_states' = any(started)) then
update public.check_states t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.check_artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'comment_list_marks' = any(started)) then
update public.comment_list_marks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_list_marks' = any(started)) then
update public.comment_list_marks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'comment_watermarks' = any(started)) then
update public.comment_watermarks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_watermarks' = any(started)) then
update public.comment_watermarks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'decision_keeps' = any(started)) then
update public.decision_keeps t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'decision_keeps' = any(started)) then
update public.decision_keeps t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_ask_block_authors' = any(started)) then
update public.doc_ask_block_authors t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_ask_block_authors' = any(started)) then
update public.doc_ask_block_authors t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_closed_edit_sources' = any(started)) then
update public.doc_closed_edit_sources t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_closed_edit_sources' = any(started)) then
update public.doc_closed_edit_sources t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_conditional_edit_queue' = any(started)) then
update public.doc_conditional_edit_queue t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_conditional_edit_queue' = any(started)) then
update public.doc_conditional_edit_queue t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_guarded_ranges' = any(started)) then
update public.doc_guarded_ranges t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_guarded_ranges' = any(started)) then
update public.doc_guarded_ranges t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_pending_authors' = any(started)) then
update public.doc_pending_authors t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_pending_authors' = any(started)) then
update public.doc_pending_authors t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_refused_clients' = any(started)) then
update public.doc_refused_clients t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_refused_clients' = any(started)) then
update public.doc_refused_clients t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_retired_clients' = any(started)) then
update public.doc_retired_clients t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_retired_clients' = any(started)) then
update public.doc_retired_clients t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'document_block_versions' = any(started)) then
update public.document_block_versions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'document_block_versions' = any(started)) then
update public.document_block_versions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'document_blocks' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.document_blocks t, (select (new).*) p where p.id = t.artifact_id order by t.artifact_id, t.block_id for update of t;
end if;
update public.document_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'document_blocks' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.document_blocks t, (select (old).*) p where p.id = t.artifact_id order by t.artifact_id, t.block_id for update of t;
end if;
update public.document_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'document_edit_notices' = any(started)) then
update public.document_edit_notices t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'document_edit_notices' = any(started)) then
update public.document_edit_notices t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'document_search' = any(started)) then
update public.document_search t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'document_search' = any(started)) then
update public.document_search t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.owner_key = p.id::text and t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1);
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.owner_key = p.id::text and t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1);
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'file_text' = any(started)) then
update public.file_text t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'file_text' = any(started)) then
update public.file_text t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'document' and p.id::text = (t.data ->> 'id');
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'document' and p.id::text = (t.data ->> 'id');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document' and p.id::text = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'document' and p.id::text = t.item_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'question_document_revisions' = any(started)) then
update public.question_document_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'question_document_revisions' = any(started)) then
update public.question_document_revisions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'question_owner_revisions' = any(started)) then
update public.question_owner_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'question_owner_revisions' = any(started)) then
update public.question_owner_revisions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'question_version_revisions' = any(started)) then
update public.question_version_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'question_version_revisions' = any(started)) then
update public.question_version_revisions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'reference_excerpt_freshness' = any(started)) then
update public.reference_excerpt_freshness t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'reference_excerpt_freshness' = any(started)) then
update public.reference_excerpt_freshness t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'reference_excerpt_owed' = any(started)) then
update public.reference_excerpt_owed t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'reference_excerpt_owed' = any(started)) then
update public.reference_excerpt_owed t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'document' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'document' and p.id::text = t.id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'user_document_reads' = any(started)) then
update public.user_document_reads t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'user_document_reads' = any(started)) then
update public.user_document_reads t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.source_artifact_id) or (t.suggested_id = any(array[p.ref_key, p.id::text]) and t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id)) or (split_part(t.suggested_id, '#', 1) collate "C" = p.ref_key and t.suggested_id collate "C" >= p.ref_key and t.suggested_id collate "C" < p.ref_key || '$' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1));
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.source_artifact_id) or (t.suggested_id = any(array[p.ref_key, p.id::text]) and t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id)) or (split_part(t.suggested_id, '#', 1) collate "C" = p.ref_key and t.suggested_id collate "C" >= p.ref_key and t.suggested_id collate "C" < p.ref_key || '$' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1));
end if;
end if;
return null;
end
$$;
revoke all on function public.artifacts_row_security_propagate() from public;
create or replace function public.asks_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'ask' and p.id::text = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
else
  if not (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.asks held where held.ctid = new.ctid for update;
  if old.project_key is null and new.project_key is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'definitions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.definitions t, (select (new).*) p where p.id = t.ask_id order by t.id for update of t;
end if;
update public.definitions t set "project" = t."project" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'definitions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.definitions t, (select (old).*) p where p.id = t.ask_id order by t.id for update of t;
end if;
update public.definitions t set "project" = t."project" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.search_text_versions t, (select (new).*) p where t.kind = 'ask' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.search_text_versions t, (select (old).*) p where t.kind = 'ask' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.id;
end if;
if (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'ask' and p.id::text = t.from_id) or (split_part(t.from_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.from_id collate "C" >= 'ask/' || p.id::text and t.from_id collate "C" < 'ask/' || p.id::text || '0' and t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'ask/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)) or (t.to_kind = 'ask' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind = 'ask' and p.id::text = t.from_id) or (split_part(t.from_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.from_id collate "C" >= 'ask/' || p.id::text and t.from_id collate "C" < 'ask/' || p.id::text || '0' and t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'ask/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)) or (t.to_kind = 'ask' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.ask_id) or (t.to_kind = 'ask' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.ask_id) or (t.to_kind = 'ask' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (new).*) p where (t.kind = 'ask' and p.id::text = t.id) or (split_part(t.id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.id collate "C" >= 'ask/' || p.id::text and t.id collate "C" < 'ask/' || p.id::text || '0' and t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'ask/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (t.kind = 'ask' and p.id::text = t.id) or (split_part(t.id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.id collate "C" >= 'ask/' || p.id::text and t.id collate "C" < 'ask/' || p.id::text || '0' and t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'ask/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (old).*) p where (t.kind = 'ask' and p.id::text = t.id) or (split_part(t.id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.id collate "C" >= 'ask/' || p.id::text and t.id collate "C" < 'ask/' || p.id::text || '0' and t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'ask/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where (t.kind = 'ask' and p.id::text = t.id) or (split_part(t.id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.id collate "C" >= 'ask/' || p.id::text and t.id collate "C" < 'ask/' || p.id::text || '0' and t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'ask/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2));
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (new).*) p where split_part(t.id, '#', 1) = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where split_part(t.id, '#', 1) = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (old).*) p where split_part(t.id, '#', 1) = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where split_part(t.id, '#', 1) = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
end if;
if (started is null or 'answer_agreements' = any(started)) then
update public.answer_agreements t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'answer_agreements' = any(started)) then
update public.answer_agreements t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_block_state' = any(started)) then
update public.ask_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_state' = any(started)) then
update public.ask_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_block_texts' = any(started)) then
update public.ask_block_texts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_texts' = any(started)) then
update public.ask_block_texts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_blocks' = any(started)) then
update public.ask_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_blocks' = any(started)) then
update public.ask_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_followers' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.ask_followers t, (select (new).*) p where p.id = t.ask_id order by t.ask_id, t.session_id for update of t;
end if;
update public.ask_followers t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_followers' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.ask_followers t, (select (old).*) p where p.id = t.ask_id order by t.ask_id, t.session_id for update of t;
end if;
update public.ask_followers t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_rewrites' = any(started)) then
update public.ask_rewrites t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_rewrites' = any(started)) then
update public.ask_rewrites t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.owner_key = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.owner_key = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
end if;
if (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'ask' and p.id::text = (t.data ->> 'id');
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'ask' and p.id::text = (t.data ->> 'id');
end if;
if (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.item_id;
end if;
if (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'push_waits' = any(started)) then
update public.push_waits t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'push_waits' = any(started)) then
update public.push_waits t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.id;
end if;
if (started is null or 'user_ask_snooze' = any(started)) then
update public.user_ask_snooze t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_ask_snooze' = any(started)) then
update public.user_ask_snooze t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id = t.thread_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id = t.thread_id;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.source_ask_id) or (t.suggested_kind = 'ask' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.suggested_id collate "C" >= 'ask/' || p.id::text and t.suggested_id collate "C" < 'ask/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.source_ask_id) or (t.suggested_kind = 'ask' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.suggested_id collate "C" >= 'ask/' || p.id::text and t.suggested_id collate "C" < 'ask/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2));
end if;
end if;
return null;
end
$$;
revoke all on function public.asks_row_security_propagate() from public;
create or replace function public.check_results_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.check_results held where held.ctid = new.ctid for update;
  if old.project_key is null and new.project_key is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'result' and p.id::text = t.from_id) or (t.to_kind = 'result' and p.id::text = t.to_id);
end if;
if (new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind = 'result' and p.id::text = t.from_id) or (t.to_kind = 'result' and p.id::text = t.to_id);
end if;
if (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'result' and p.id::text = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'result' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (old).*) p where t.kind = 'result' and p.id::text = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'result' and p.id::text = t.id;
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
end if;
if (started is null or 'check_result_retractions' = any(started)) then
update public.check_result_retractions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.result_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'check_result_retractions' = any(started)) then
update public.check_result_retractions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.result_id;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'result' and p.id::text = t.suggested_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'result' and p.id::text = t.suggested_id;
end if;
end if;
return null;
end
$$;
revoke all on function public.check_results_row_security_propagate() from public;
create or replace function public.comments_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'comment' and p.id::text = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.id;
else
  if not (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.comments held where held.ctid = new.ctid for update;
  if old.project_key is null and new.project_key is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (new).*) p where p.id = t.comment_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (old).*) p where p.id = t.comment_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.search_text_versions t, (select (new).*) p where t.kind = 'comment' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.search_text_versions t, (select (old).*) p where t.kind = 'comment' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'comment' and p.id::text = t.id;
end if;
if (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'comment' and p.id::text = t.from_id) or (split_part(t.from_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.from_id collate "C" >= 'comment/' || p.id::text and t.from_id collate "C" < 'comment/' || p.id::text || '0' and t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'comment/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)) or (t.to_kind = 'comment' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind = 'comment' and p.id::text = t.from_id) or (split_part(t.from_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.from_id collate "C" >= 'comment/' || p.id::text and t.from_id collate "C" < 'comment/' || p.id::text || '0' and t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'comment/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)) or (t.to_kind = 'comment' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.comment_id) or (t.to_kind = 'comment' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.comment_id) or (t.to_kind = 'comment' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (new).*) p where (t.kind = 'comment' and p.id::text = t.id) or (split_part(t.id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.id collate "C" >= 'comment/' || p.id::text and t.id collate "C" < 'comment/' || p.id::text || '0' and t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'comment/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (t.kind = 'comment' and p.id::text = t.id) or (split_part(t.id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.id collate "C" >= 'comment/' || p.id::text and t.id collate "C" < 'comment/' || p.id::text || '0' and t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'comment/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (old).*) p where (t.kind = 'comment' and p.id::text = t.id) or (split_part(t.id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.id collate "C" >= 'comment/' || p.id::text and t.id collate "C" < 'comment/' || p.id::text || '0' and t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'comment/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where (t.kind = 'comment' and p.id::text = t.id) or (split_part(t.id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.id collate "C" >= 'comment/' || p.id::text and t.id collate "C" < 'comment/' || p.id::text || '0' and t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'comment/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2));
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (new).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (old).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
end if;
if (started is null or 'comment_block_state' = any(started)) then
update public.comment_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_state' = any(started)) then
update public.comment_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_block_texts' = any(started)) then
update public.comment_block_texts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_texts' = any(started)) then
update public.comment_block_texts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_blocks' = any(started)) then
update public.comment_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_blocks' = any(started)) then
update public.comment_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_fallback_copies' = any(started)) then
update public.comment_fallback_copies t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_fallback_copies' = any(started)) then
update public.comment_fallback_copies t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_mentions' = any(started)) then
update public.comment_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_mentions' = any(started)) then
update public.comment_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_thread_follows' = any(started)) then
update public.comment_thread_follows t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_thread_follows' = any(started)) then
update public.comment_thread_follows t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.owner_key = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.owner_key = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
end if;
if (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'comment' and p.id::text = (t.data ->> 'id');
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'comment' and p.id::text = (t.data ->> 'id');
end if;
if (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'comment' and p.id::text = t.item_id;
end if;
if (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind = 'comment' and p.id = t.post_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (old).*) p where t.post_kind = 'comment' and p.id = t.post_id;
end if;
if (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'comment' and p.id::text = t.id;
end if;
if (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id = t.thread_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'comment' and p.id = t.thread_id;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (t.suggested_kind = 'comment' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.suggested_id collate "C" >= 'comment/' || p.id::text and t.suggested_id collate "C" < 'comment/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (t.suggested_kind = 'comment' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.suggested_id collate "C" >= 'comment/' || p.id::text and t.suggested_id collate "C" < 'comment/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2));
end if;
end if;
return null;
end
$$;
revoke all on function public.comments_row_security_propagate() from public;
create or replace function public.components_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
else
  if not (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.components held where held.ctid = new.ctid for update;
  if old.project_key is null and new.project_key is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'component' and p.project_key || '/' || p.id = t.from_id) or (t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id);
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind = 'component' and p.project_key || '/' || p.id = t.from_id) or (t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id);
end if;
if (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'component' and p.project_key || '/' || p.id = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'component' and p.project_key || '/' || p.id = t.id;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (old).*) p where t.kind = 'component' and p.project_key || '/' || p.id = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'component' and p.project_key || '/' || p.id = t.id;
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'component' and p.project_key || '/' || p.id = t.suggested_id;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'component' and p.project_key || '/' || p.id = t.suggested_id;
end if;
end if;
return null;
end
$$;
revoke all on function public.components_row_security_propagate() from public;
create or replace function public.delivery_pull_requests_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) then return null; end if;
  perform 1 from public.delivery_pull_requests held where held.ctid = new.ctid for update;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.kind = 'pull_request' and lower(p.repo) = lower(t.repo) and p.number::text = t.ref and p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.kind = 'pull_request' and lower(p.repo) = lower(t.repo) and p.number::text = t.ref and p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end);
end if;
end if;
return null;
end
$$;
revoke all on function public.delivery_pull_requests_row_security_propagate() from public;
create or replace function public.delivery_runs_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) then return null; end if;
  perform 1 from public.delivery_runs held where held.ctid = new.ctid for update;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.kind in ('run', 'run_job') and lower(p.repo) = lower(t.repo) and p.run_id::text = t.ref and p.run_id = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end);
end if;
if (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) and (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.kind in ('run', 'run_job') and lower(p.repo) = lower(t.repo) and p.run_id::text = t.ref and p.run_id = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end);
end if;
if (started is null or 'delivery_run_jobs' = any(started)) then
update public.delivery_run_jobs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.run_id = t.run_id;
end if;
if (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) and (started is null or 'delivery_run_jobs' = any(started)) then
update public.delivery_run_jobs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = t.repo and p.run_id = t.run_id;
end if;
if (started is null or 'delivery_run_warnings' = any(started)) then
update public.delivery_run_warnings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.run_id = t.run_id;
end if;
if (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) and (started is null or 'delivery_run_warnings' = any(started)) then
update public.delivery_run_warnings t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = t.repo and p.run_id = t.run_id;
end if;
if (started is null or 'deploys' = any(started)) then
update public.deploys t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.source = 'delivery_run' and lower(p.repo) = lower(t.repo) and p.run_id = t.run_id;
end if;
if (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) and (started is null or 'deploys' = any(started)) then
update public.deploys t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.source = 'delivery_run' and lower(p.repo) = lower(t.repo) and p.run_id = t.run_id;
end if;
end if;
return null;
end
$$;
revoke all on function public.delivery_runs_row_security_propagate() from public;
create or replace function public.graph_nodes_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if new.kind = 'lens_kind' then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and p.kind = 'lens_kind';
end if;
if new.kind = 'lens_kind' then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and p.kind = 'lens_kind';
end if;
if new.kind = 'lens_kind' then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and p.kind = 'lens_kind';
end if;
if new.kind = 'lens_kind' then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and p.kind = 'lens_kind';
end if;
if new.kind = 'lens_kind' then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and p.kind = 'lens_kind';
end if;
if new.kind = 'lens_kind' then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and p.kind = 'lens_kind';
end if;
else
  if not (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.subject_parties is distinct from old.subject_parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.kind is distinct from old.kind) then return null; end if;
  perform 1 from public.graph_nodes held where held.ctid = new.ctid for update;
  if old.subject_project is null and old.owner is null and (new.subject_project is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'workflow_tuples' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.subject_parties is distinct from old.subject_parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.kind is distinct from old.kind) then
  perform 1 from (select t.* from public.workflow_tuples t, (select (new).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id) t, public.workflow_nodes p where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue' order by p.kind, p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'workflow_tuples' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.subject_parties is distinct from old.subject_parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.kind is distinct from old.kind) then
  perform 1 from (select t.* from public.workflow_tuples t, (select (old).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id) t, public.workflow_nodes p where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue' order by p.kind, p.id for no key update of p;
end if;
end if;
if (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind <> 'value' and t.from_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.from_kind when 'lens_block' then 'block' else t.from_kind end and p.id = t.from_id) or (t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id);
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind <> 'value' and t.from_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.from_kind when 'lens_block' then 'block' else t.from_kind end and p.id = t.from_id) or (t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id);
end if;
if (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
end if;
if (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
end if;
if (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
end if;
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where ((t.to_kind <> 'value' and p.kind = t.from_kind and p.id = t.from_id) or (t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id)) and not (p.kind = 'session' and exists (select from public.agent_sessions session_row where session_row.id = p.id));
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where ((t.to_kind <> 'value' and p.kind = t.from_kind and p.id = t.from_id) or (t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id)) and not (p.kind = 'session' and exists (select from public.agent_sessions session_row where session_row.id = p.id));
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind <> 'value' and t.suggested_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end and p.id = t.suggested_id;
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind <> 'value' and t.suggested_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end and p.id = t.suggested_id;
end if;
end if;
return null;
end
$$;
revoke all on function public.graph_nodes_row_security_propagate() from public;
create or replace function public.handoffs_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.handoffs held where held.ctid = new.ctid for update;
  if old.project_key is null and new.project_key is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'handoff' and p.id::text = t.from_id and p.id = (case when (t.from_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.from_id)::uuid end)) or (t.to_kind = 'handoff' and p.id::text = t.to_id and p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end));
end if;
if (new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind = 'handoff' and p.id::text = t.from_id and p.id = (case when (t.from_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.from_id)::uuid end)) or (t.to_kind = 'handoff' and p.id::text = t.to_id and p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end));
end if;
if (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id and p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end);
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id and p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end);
end if;
if (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id and p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end);
end if;
if (new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id and p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end);
end if;
if (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id and p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end);
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id and p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end);
end if;
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id and p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end);
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id and p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end);
end if;
if (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'handoff' and p.id::text = t.id and p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'handoff' and p.id::text = t.id and p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end);
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (old).*) p where t.kind = 'handoff' and p.id::text = t.id and p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'handoff' and p.id::text = t.id and p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end);
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id and p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end);
end if;
if (new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id and p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end);
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id and p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end);
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id and p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end);
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'handoff' and p.id::text = t.suggested_id and p.id = (case when (t.suggested_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.suggested_id)::uuid end);
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'handoff' and p.id::text = t.suggested_id and p.id = (case when (t.suggested_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.suggested_id)::uuid end);
end if;
end if;
return null;
end
$$;
revoke all on function public.handoffs_row_security_propagate() from public;
create or replace function public.issues_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'issue' and p.key = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'issue' and p.key = t.id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
end if;
return null;
end
$$;
revoke all on function public.issues_row_security_propagate() from public;
create or replace function public.messages_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.messages p, (select (new).*) t where p.in_reply_to = t.id and p.project_key is null order by p.created_at, p.id for update of p;
end if;
update public.messages p set "project_key" = p."project_key" from (select (new).*) t where p.in_reply_to = t.id and p.project_key is null;
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'message' and p.id::text = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id::text = t.id;
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then return null; end if;
  perform 1 from public.messages held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (new).*) p where p.id = t.message_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (old).*) p where p.id = t.message_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) then
if current_setting('dispatch.key_fill', true) is distinct from 'messages' then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.messages p, (select (new).*) t where (p.in_reply_to = t.id and p.project_key is null) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null) order by p.created_at, p.id for update of p;
end if;
update public.messages p set "project_key" = p."project_key" from (select (new).*) t where (p.in_reply_to = t.id and p.project_key is null) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null);
end if;
end if;
if (new.id is distinct from old.id) then
if current_setting('dispatch.key_fill', true) is distinct from 'messages' then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.messages p, (select (old).*) t where (p.in_reply_to = t.id and p.project_key is null) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null) order by p.created_at, p.id for update of p;
end if;
update public.messages p set "project_key" = p."project_key" from (select (old).*) t where (p.in_reply_to = t.id and p.project_key is null) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.search_text_versions t, (select (new).*) p where t.kind = 'message' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.search_text_versions t, (select (old).*) p where t.kind = 'message' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'message' and p.id::text = t.id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.broadcast_id is distinct from old.broadcast_id) then
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
end if;
if (new.broadcast_id is distinct from old.broadcast_id) then
update public.broadcasts p set "project_key" = p."project_key" from (select (old).*) t where p.id = t.broadcast_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'message' and p.id::text = t.from_id) or (split_part(t.from_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.from_id collate "C" >= 'message/' || p.id::text and t.from_id collate "C" < 'message/' || p.id::text || '0' and t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'message/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)) or (t.to_kind = 'message' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind = 'message' and p.id::text = t.from_id) or (split_part(t.from_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.from_id collate "C" >= 'message/' || p.id::text and t.from_id collate "C" < 'message/' || p.id::text || '0' and t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'message/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)) or (t.to_kind = 'message' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.message_id) or (t.to_kind = 'message' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.message_id) or (t.to_kind = 'message' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.graph_nodes t, (select (new).*) p where (t.kind = 'message' and p.id::text = t.id) or (split_part(t.id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.id collate "C" >= 'message/' || p.id::text and t.id collate "C" < 'message/' || p.id::text || '0' and t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'message/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (t.kind = 'message' and p.id::text = t.id) or (split_part(t.id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.id collate "C" >= 'message/' || p.id::text and t.id collate "C" < 'message/' || p.id::text || '0' and t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'message/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.graph_nodes t, (select (old).*) p where (t.kind = 'message' and p.id::text = t.id) or (split_part(t.id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.id collate "C" >= 'message/' || p.id::text and t.id collate "C" < 'message/' || p.id::text || '0' and t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'message/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where (t.kind = 'message' and p.id::text = t.id) or (split_part(t.id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.id collate "C" >= 'message/' || p.id::text and t.id collate "C" < 'message/' || p.id::text || '0' and t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'message/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2));
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0' and t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.embeddings t, (select (new).*) p where split_part(t.id, '#', 1) = 'message/' || p.id::text and t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where split_part(t.id, '#', 1) = 'message/' || p.id::text and t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.embeddings t, (select (old).*) p where split_part(t.id, '#', 1) = 'message/' || p.id::text and t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where split_part(t.id, '#', 1) = 'message/' || p.id::text and t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.owner_key = 'message/' || p.id::text and t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.owner_key = 'message/' || p.id::text and t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'message' and p.id::text = (t.data ->> 'id');
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'message' and p.id::text = (t.data ->> 'id');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message' and p.id::text = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'message' and p.id::text = t.item_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (old).*) p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'message_block_state' = any(started)) then
update public.message_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_state' = any(started)) then
update public.message_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'message_blocks' = any(started)) then
update public.message_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_blocks' = any(started)) then
update public.message_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'message_send_request_keys' = any(started)) then
update public.message_send_request_keys t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_send_request_keys' = any(started)) then
update public.message_send_request_keys t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'message' and p.id::text = t.id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'user_agent_thread_dismissed' = any(started)) then
update public.user_agent_thread_dismissed t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_agent_thread_dismissed' = any(started)) then
update public.user_agent_thread_dismissed t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id = t.thread_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'message' and p.id = t.thread_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (t.suggested_kind = 'message' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.suggested_id collate "C" >= 'message/' || p.id::text and t.suggested_id collate "C" < 'message/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2));
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (t.suggested_kind = 'message' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.suggested_id collate "C" >= 'message/' || p.id::text and t.suggested_id collate "C" < 'message/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2));
end if;
end if;
return null;
end
$$;
revoke all on function public.messages_row_security_propagate() from public;
create or replace function public.priority_nodes_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.kind is distinct from old.kind) then return null; end if;
  perform 1 from public.priority_nodes held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'priority_tuples' = any(started)) then
update public.priority_tuples t set "project_key" = t."project_key" from (select (new).*) p where ((t.to_kind <> 'value' or t.to_kind = 'value') and p.kind = t.from_kind and p.id = t.from_id) or (t.to_kind <> 'value' and p.kind = t.to_kind and p.id = t.to_id);
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'priority_tuples' = any(started)) then
update public.priority_tuples t set "project_key" = t."project_key" from (select (old).*) p where ((t.to_kind <> 'value' or t.to_kind = 'value') and p.kind = t.from_kind and p.id = t.from_id) or (t.to_kind <> 'value' and p.kind = t.to_kind and p.id = t.to_id);
end if;
end if;
return null;
end
$$;
revoke all on function public.priority_nodes_row_security_propagate() from public;
create or replace function public.projects_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where (p.key = t.project_key) or (t.kind = 'role' and p.key = upper(substring(t.id from '^legion-([a-z][a-z0-9]{1,9})-.'))) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (p.key = t.project_key) or (t.kind = 'role' and p.key = upper(substring(t.id from '^legion-([a-z][a-z0-9]{1,9})-.')));
end if;
return null;
end
$$;
revoke all on function public.projects_row_security_propagate() from public;
create or replace function public.pull_request_heads_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo or new.head_sha is distinct from old.head_sha) then return null; end if;
  perform 1 from public.pull_request_heads held where held.ctid = new.ctid for update;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo or new.head_sha is distinct from old.head_sha) then
  perform 1 from public.delivery_runs t, (select (new).*) p where p.number = t.pr_number and lower(p.repo) = lower(t.repo) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.pr_number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo or new.head_sha is distinct from old.head_sha) then
  perform 1 from public.delivery_runs t, (select (old).*) p where p.number = t.pr_number and lower(p.repo) = lower(t.repo) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.pr_number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'ci_check_runs' = any(started)) then
update public.ci_check_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_check_runs' = any(started)) then
update public.ci_check_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)));
end if;
if (started is null or 'ci_check_suites' = any(started)) then
update public.ci_check_suites t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_check_suites' = any(started)) then
update public.ci_check_suites t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)));
end if;
if (started is null or 'ci_commit_statuses' = any(started)) then
update public.ci_commit_statuses t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_commit_statuses' = any(started)) then
update public.ci_commit_statuses t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)));
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_merged_head_runs' = any(started)) then
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.pull_request and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_merged_head_runs' = any(started)) then
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.pull_request and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'ci_workflow_jobs' = any(started)) then
update public.ci_workflow_jobs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_workflow_jobs' = any(started)) then
update public.ci_workflow_jobs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)));
end if;
if (started is null or 'ci_workflow_runs' = any(started)) then
update public.ci_workflow_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_workflow_runs' = any(started)) then
update public.ci_workflow_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)));
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_outcomes' = any(started)) then
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_outcomes' = any(started)) then
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_pull_request_claims' = any(started)) then
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_pull_request_claims' = any(started)) then
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_left' = any(started)) then
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_left' = any(started)) then
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tells' = any(started)) then
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tells' = any(started)) then
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) or (lower(p.repo) = lower(t.repo) and p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) or (p.number = t.number and lower(p.repo) = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) or (lower(p.repo) = lower(t.repo) and p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) or (p.number = t.number and lower(p.repo) = lower(t.repo));
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_events' = any(started)) then
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_events' = any(started)) then
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_label_writes' = any(started)) then
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_label_writes' = any(started)) then
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_event_window_checks' = any(started)) then
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_event_window_checks' = any(started)) then
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_former_heads' = any(started)) then
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_former_heads' = any(started)) then
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_link_reads' = any(started)) then
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_link_reads' = any(started)) then
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reads_owed' = any(started)) then
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reads_owed' = any(started)) then
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reviews' = any(started)) then
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reviews' = any(started)) then
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_checks' = any(started)) then
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_checks' = any(started)) then
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_facts' = any(started)) then
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_facts' = any(started)) then
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_files' = any(started)) then
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_files' = any(started)) then
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
end if;
return null;
end
$$;
revoke all on function public.pull_request_heads_row_security_propagate() from public;
create or replace function public.workflow_nodes_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.kind is distinct from old.kind) then return null; end if;
  perform 1 from public.workflow_nodes held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where ((t.to_kind <> 'value' or t.to_kind = 'value') and p.kind = t.from_kind and p.id = t.from_id) or (t.to_kind <> 'value' and p.kind = t.to_kind and p.id = t.to_id);
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where ((t.to_kind <> 'value' or t.to_kind = 'value') and p.kind = t.from_kind and p.id = t.from_id) or (t.to_kind <> 'value' and p.kind = t.to_kind and p.id = t.to_id);
end if;
end if;
return null;
end
$$;
revoke all on function public.workflow_nodes_row_security_propagate() from public;
create or replace function public.workflow_tuples_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.workflow_nodes p, (select (new).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue' order by p.kind, p.id for update of p;
end if;
update public.workflow_nodes p set "project_key" = p."project_key" from (select (new).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue';
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.kind is distinct from old.kind or new.to_kind is distinct from old.to_kind) then return null; end if;
  perform 1 from public.workflow_tuples held where held.ctid = new.ctid for update;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.kind is distinct from old.kind or new.to_kind is distinct from old.to_kind) then
  perform 1 from public.workflow_nodes p, (select (new).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue' order by p.kind, p.id for update of p;
end if;
update public.workflow_nodes p set "project_key" = p."project_key" from (select (new).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue';
if (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.kind is distinct from old.kind or new.to_kind is distinct from old.to_kind) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.kind is distinct from old.kind or new.to_kind is distinct from old.to_kind) then
  perform 1 from public.workflow_nodes p, (select (old).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue' order by p.kind, p.id for update of p;
end if;
update public.workflow_nodes p set "project_key" = p."project_key" from (select (old).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue';
end if;
end if;
return null;
end
$$;
revoke all on function public.workflow_tuples_row_security_propagate() from public;
lock table "public"."artifacts",
  "public"."agent_sessions",
  "public"."ask_block_refs",
  "public"."asks",
  "public"."block_refs",
  "public"."check_results",
  "public"."ci_check_runs",
  "public"."ci_check_suites",
  "public"."ci_commit_statuses",
  "public"."ci_merged_head_runs",
  "public"."ci_workflow_jobs",
  "public"."ci_workflow_runs",
  "public"."comment_block_refs",
  "public"."comments",
  "public"."components",
  "public"."delivery_changes",
  "public"."delivery_pull_requests",
  "public"."delivery_run_jobs",
  "public"."delivery_run_warnings",
  "public"."delivery_runs",
  "public"."deploys",
  "public"."graph_nodes",
  "public"."graph_tuples",
  "public"."handoffs",
  "public"."issue_resolved",
  "public"."issues",
  "public"."merge_bot_outcomes",
  "public"."merge_bot_pull_request_claims",
  "public"."merge_bot_staging_left",
  "public"."merge_bot_tells",
  "public"."merge_bot_tree_checks",
  "public"."merge_window_events",
  "public"."merge_window_label_writes",
  "public"."merge_window_stack_lending",
  "public"."message_block_refs",
  "public"."messages",
  "public"."priority_members",
  "public"."priority_nodes",
  "public"."priority_tuples",
  "public"."projects",
  "public"."pull_request_attribution_moves",
  "public"."pull_request_event_window_checks",
  "public"."pull_request_former_heads",
  "public"."pull_request_heads",
  "public"."pull_request_link_reads",
  "public"."pull_request_reads_owed",
  "public"."pull_request_reviews",
  "public"."pull_request_window_checks",
  "public"."pull_request_window_facts",
  "public"."pull_request_window_files",
  "public"."refs",
  "public"."workflow_nodes",
  "public"."workflow_tuples",
  "public"."write_suggestions"
  in share row exclusive mode nowait;
create or replace trigger zz_row_security_stamp before insert or update of "ask_id", "copied_owner_required", "copied_parties", "copied_project_keys", "project_key", "target_owner_required", "target_parties", "target_project_key", "to_id", "to_kind" on public.ask_block_refs for each row execute function public.ask_block_refs_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.ask_block_refs for each row when (((old.project_key is null) or old.target_project_key is null) and ((new.project_key is null) or new.target_project_key is null)) execute function public.ask_block_refs_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "copied_owner_required", "copied_parties", "copied_project_keys", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_key", "to_id", "to_kind" on public.block_refs for each row execute function public.block_refs_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.block_refs for each row when (((old.project_key is null and old.owner is null) or old.target_project_key is null) and ((new.project_key is null and new.owner is null) or new.target_project_key is null)) execute function public.block_refs_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "head_sha", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.ci_check_runs for each row execute function public.ci_check_runs_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.ci_check_runs for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.ci_check_runs_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "head_sha", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.ci_check_suites for each row execute function public.ci_check_suites_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.ci_check_suites for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.ci_check_suites_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "head_sha", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.ci_commit_statuses for each row execute function public.ci_commit_statuses_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.ci_commit_statuses for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.ci_commit_statuses_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "pull_request", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.ci_merged_head_runs for each row execute function public.ci_merged_head_runs_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.ci_merged_head_runs for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.ci_merged_head_runs_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "head_sha", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.ci_workflow_jobs for each row execute function public.ci_workflow_jobs_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.ci_workflow_jobs for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.ci_workflow_jobs_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "head_sha", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.ci_workflow_runs for each row execute function public.ci_workflow_runs_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.ci_workflow_runs for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.ci_workflow_runs_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "comment_id", "copied_owner_required", "copied_parties", "copied_project_keys", "project_key", "target_owner_required", "target_parties", "target_project_key", "to_id", "to_kind" on public.comment_block_refs for each row execute function public.comment_block_refs_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.comment_block_refs for each row when (((old.project_key is null) or old.target_project_key is null) and ((new.project_key is null) or new.target_project_key is null)) execute function public.comment_block_refs_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "kind", "ref", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.delivery_changes for each row execute function public.delivery_changes_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.delivery_changes for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.delivery_changes_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "issue_key", "target_owner_required", "target_parties", "target_project_keys" on public.delivery_pull_requests for each row execute function public.delivery_pull_requests_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.delivery_pull_requests for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.delivery_pull_requests_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "repo", "run_id", "target_owner_required", "target_parties", "target_project_keys" on public.delivery_run_jobs for each row execute function public.delivery_run_jobs_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.delivery_run_jobs for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.delivery_run_jobs_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "repo", "run_id", "target_owner_required", "target_parties", "target_project_keys" on public.delivery_run_warnings for each row execute function public.delivery_run_warnings_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.delivery_run_warnings for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.delivery_run_warnings_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "pr_number", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.delivery_runs for each row execute function public.delivery_runs_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.delivery_runs for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.delivery_runs_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "repo", "run_id", "source", "target_owner_required", "target_parties", "target_project_keys" on public.deploys for each row execute function public.deploys_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.deploys for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.deploys_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "id", "kind", "made_by", "owner", "project_key", "subject_parties", "subject_project", "target_owner_required", "target_parties", "target_project_keys" on public.graph_nodes for each row execute function public.graph_nodes_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.graph_nodes for each row when (((old.subject_project is null and old.owner is null) or old.target_project_keys is null) and ((new.subject_project is null and new.owner is null) or new.target_project_keys is null)) execute function public.graph_nodes_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "from_id", "from_kind", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_keys", "to_id", "to_kind", "who" on public.graph_tuples for each row execute function public.graph_tuples_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.graph_tuples for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.graph_tuples_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.issue_resolved for each row execute function public.issue_resolved_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.issue_resolved for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.issue_resolved_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "number", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.merge_bot_outcomes for each row execute function public.merge_bot_outcomes_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.merge_bot_outcomes for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.merge_bot_outcomes_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "body_issue_key", "copied_owner_required", "copied_parties", "copied_project_keys", "number", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.merge_bot_pull_request_claims for each row execute function public.merge_bot_pull_request_claims_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.merge_bot_pull_request_claims for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.merge_bot_pull_request_claims_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "issue_key", "number", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.merge_bot_staging_left for each row execute function public.merge_bot_staging_left_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.merge_bot_staging_left for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.merge_bot_staging_left_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "number", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.merge_bot_tells for each row execute function public.merge_bot_tells_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.merge_bot_tells for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.merge_bot_tells_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "head_sha", "members", "number", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.merge_bot_tree_checks for each row execute function public.merge_bot_tree_checks_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.merge_bot_tree_checks for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.merge_bot_tree_checks_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "number", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.merge_window_events for each row execute function public.merge_window_events_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.merge_window_events for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.merge_window_events_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "number", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.merge_window_label_writes for each row execute function public.merge_window_label_writes_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.merge_window_label_writes for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.merge_window_label_writes_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "lender_issue", "lower_issue", "target_owner_required", "target_parties", "target_project_keys" on public.merge_window_stack_lending for each row execute function public.merge_window_stack_lending_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.merge_window_stack_lending for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.merge_window_stack_lending_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "message_id", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_key", "to_id", "to_kind" on public.message_block_refs for each row execute function public.message_block_refs_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.message_block_refs for each row when (((old.project_key is null and old.owner is null) or old.target_project_key is null) and ((new.project_key is null and new.owner is null) or new.target_project_key is null)) execute function public.message_block_refs_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.priority_members for each row execute function public.priority_members_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.priority_members for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.priority_members_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "owner", "parties", "project_key" on public.priority_nodes for each row execute function public.priority_nodes_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.priority_nodes for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.priority_nodes_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "from_id", "from_kind", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_keys", "to_id", "to_kind" on public.priority_tuples for each row execute function public.priority_tuples_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.priority_tuples for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.priority_tuples_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "from_key", "target_owner_required", "target_parties", "target_project_keys", "to_key" on public.pull_request_attribution_moves for each row execute function public.pull_request_attribution_moves_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.pull_request_attribution_moves for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.pull_request_attribution_moves_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "number", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.pull_request_event_window_checks for each row execute function public.pull_request_event_window_checks_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.pull_request_event_window_checks for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.pull_request_event_window_checks_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "number", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.pull_request_former_heads for each row execute function public.pull_request_former_heads_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.pull_request_former_heads for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.pull_request_former_heads_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "issue_key", "target_owner_required", "target_parties", "target_project_keys" on public.pull_request_heads for each row execute function public.pull_request_heads_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.pull_request_heads for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.pull_request_heads_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "number", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.pull_request_link_reads for each row execute function public.pull_request_link_reads_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.pull_request_link_reads for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.pull_request_link_reads_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "number", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.pull_request_reads_owed for each row execute function public.pull_request_reads_owed_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.pull_request_reads_owed for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.pull_request_reads_owed_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "number", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.pull_request_reviews for each row execute function public.pull_request_reviews_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.pull_request_reviews for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.pull_request_reviews_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "number", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.pull_request_window_checks for each row execute function public.pull_request_window_checks_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.pull_request_window_checks for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.pull_request_window_checks_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "number", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.pull_request_window_facts for each row execute function public.pull_request_window_facts_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.pull_request_window_facts for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.pull_request_window_facts_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "number", "repo", "target_owner_required", "target_parties", "target_project_keys" on public.pull_request_window_files for each row execute function public.pull_request_window_files_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.pull_request_window_files for each row when ((old.target_project_keys is null) and (new.target_project_keys is null)) execute function public.pull_request_window_files_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "from_id", "from_kind", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_keys", "to_id", "to_kind" on public.refs for each row execute function public.refs_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.refs for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.refs_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "id", "kind", "made_by", "owner", "parties", "project_key", "recipient_project", "writer_decides", "writer_origin", "writer_person", "writer_project", "writer_project_known", "writer_recorded" on public.workflow_nodes for each row execute function public.workflow_nodes_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_nodes for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.workflow_nodes_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "from_id", "from_kind", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_keys", "to_id", "to_kind", "who" on public.workflow_tuples for each row execute function public.workflow_tuples_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_tuples for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.workflow_tuples_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "owner", "parties", "project_key", "source_artifact_id", "source_ask_id", "source_issue_key", "suggested_id", "suggested_issue_key", "suggested_kind", "suggested_project_key", "target_owner_required", "target_parties", "target_project_keys" on public.write_suggestions for each row execute function public.write_suggestions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.write_suggestions for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.write_suggestions_row_security_stamp();
create or replace trigger zz_row_security_propagate after insert or update on public.agent_sessions for each row execute function public.agent_sessions_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.artifacts for each row execute function public.artifacts_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.asks for each row execute function public.asks_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.check_results for each row execute function public.check_results_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.comments for each row execute function public.comments_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.components for each row execute function public.components_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.delivery_pull_requests for each row execute function public.delivery_pull_requests_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.delivery_runs for each row execute function public.delivery_runs_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.graph_nodes for each row execute function public.graph_nodes_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.handoffs for each row execute function public.handoffs_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert on public.issues for each row execute function public.issues_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.messages for each row execute function public.messages_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.priority_nodes for each row execute function public.priority_nodes_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert on public.projects for each row execute function public.projects_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.pull_request_heads for each row execute function public.pull_request_heads_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.workflow_nodes for each row execute function public.workflow_nodes_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.workflow_tuples for each row execute function public.workflow_tuples_row_security_propagate();
