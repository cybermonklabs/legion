-- The functions of the next file's triggers. They lock no table, so a refused try of its locks makes none of them again.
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
source_fact_31_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_2_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_32_exists boolean := false;
source_fact_38_exists boolean := false;
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_fact_34_required boolean := false; source_fact_34_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_45_present boolean := false; source_fact_45_project text; source_fact_45_owner text; source_fact_45_parties text[];
source_6_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_7_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_8_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_9_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_10_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_17_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];
source_11_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_12_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_30_exists boolean := false;
source_13_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_15_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_fact_41_required boolean := false; source_fact_41_parties text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_16_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_fact_42_required boolean := false; source_fact_42_parties text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_18_values text[] := '{}'::text[];
source_fact_33_exists boolean := false;
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];
source_fact_44_required boolean := false; source_fact_44_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null) or old.target_project_keys is null; end if;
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
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_12_values, source_fact_31_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') and (t.to_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_19_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_13_values, source_fact_32_exists, source_fact_38_exists, source_fact_39_required, source_fact_39_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_values, source_fact_20_exists, source_fact_34_required, source_fact_34_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_2_values, source_fact_21_exists, source_fact_35_required, source_fact_35_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id)) then
if (t.ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id) then
    perform 1 from public.asks p where (p.id = t.ask_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.ask_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_45.present, false), source_home_45.project, source_home_45.owner, source_home_45.parties into source_5_present, source_fact_45_present, source_fact_45_project, source_fact_45_owner, source_fact_45_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_45 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_6_present, source_fact_5_values, source_fact_24_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_7_present, source_fact_6_values, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_8_present, source_fact_3_values, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_9_present, source_fact_4_values, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_10_present, source_fact_9_values, source_fact_17_values, source_fact_28_exists, source_fact_43_required, source_fact_43_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_10_values, source_fact_29_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_12_present, source_fact_11_values, source_fact_30_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_7_values, source_fact_15_values, source_fact_26_exists, source_fact_36_required, source_fact_36_parties, source_fact_41_required, source_fact_41_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_14_present, source_fact_8_values, source_fact_16_values, source_fact_27_exists, source_fact_37_required, source_fact_37_parties, source_fact_42_required, source_fact_42_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_15_present, source_fact_14_values, source_fact_18_values, source_fact_33_exists, source_fact_40_required, source_fact_40_parties, source_fact_44_required, source_fact_44_parties;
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
select * into k from (select home.project as key_project_key, case when not (not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_38_exists union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_38_exists union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_38_exists union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_45_project)::text as project, (source_fact_45_owner)::text as owner, (source_fact_45_parties)::text[] as parties where source_fact_45_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.target_project_keys := k.key_target_project_keys;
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
source_fact_31_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_2_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_32_exists boolean := false;
source_fact_38_exists boolean := false;
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_45_present boolean := false; source_fact_45_project text; source_fact_45_owner text; source_fact_45_parties text[];
source_4_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_fact_34_required boolean := false; source_fact_34_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_7_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_8_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_9_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_10_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_17_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];
source_11_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_12_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_30_exists boolean := false;
source_13_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_15_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_fact_41_required boolean := false; source_fact_41_parties text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_16_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_fact_42_required boolean := false; source_fact_42_parties text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_18_values text[] := '{}'::text[];
source_fact_33_exists boolean := false;
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];
source_fact_44_required boolean := false; source_fact_44_parties text[] := '{}'::text[];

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
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_12_values, source_fact_31_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') and (t.to_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_19_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_13_values, source_fact_32_exists, source_fact_38_exists, source_fact_39_required, source_fact_39_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_45.present, false), source_home_45.project, source_home_45.owner, source_home_45.parties into source_3_present, source_fact_45_present, source_fact_45_project, source_fact_45_owner, source_fact_45_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_45 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_1_values, source_fact_20_exists, source_fact_34_required, source_fact_34_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_5_present, source_fact_2_values, source_fact_21_exists, source_fact_35_required, source_fact_35_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_6_present, source_fact_5_values, source_fact_24_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_7_present, source_fact_6_values, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_8_present, source_fact_3_values, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_9_present, source_fact_4_values, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_10_present, source_fact_9_values, source_fact_17_values, source_fact_28_exists, source_fact_43_required, source_fact_43_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_10_values, source_fact_29_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_12_present, source_fact_11_values, source_fact_30_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_7_values, source_fact_15_values, source_fact_26_exists, source_fact_36_required, source_fact_36_parties, source_fact_41_required, source_fact_41_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_14_present, source_fact_8_values, source_fact_16_values, source_fact_27_exists, source_fact_37_required, source_fact_37_parties, source_fact_42_required, source_fact_42_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_15_present, source_fact_14_values, source_fact_18_values, source_fact_33_exists, source_fact_40_required, source_fact_40_parties, source_fact_44_required, source_fact_44_parties;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_38_exists union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_38_exists union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_38_exists union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_45_project)::text as project, (source_fact_45_owner)::text as owner, (source_fact_45_parties)::text[] as parties where source_fact_45_present) homes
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
revoke all on function public.block_refs_row_security_stamp() from public;
create or replace function public.broadcasts_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.broadcasts%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_2_values text[] := '{}'::text[];
source_fact_3_required boolean := false; source_fact_3_parties text[] := '{}'::text[];
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.author is distinct from old.author or new.body is distinct from old.body or new.writer_origin is distinct from old.writer_origin or new.writer_person is distinct from old.writer_person or new.writer_project is distinct from old.writer_project or new.writer_recorded is distinct from old.writer_recorded); copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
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
  select * into recorded_writer from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (null::text)::text, t.writer_origin);
end if;
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := recorded_writer.writer_project;
  new.writer_project_known := recorded_writer.writer_project_known;
  new.recipient_project := recorded_writer.recipient_project;
end if;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id)) then
if (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id) then
    perform 1 from public.messages p where (p.broadcast_id = t.id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.broadcast_id = t.id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_exists, source_fact_1_values, source_fact_2_values, source_fact_3_required, source_fact_3_parties, source_fact_4_required, source_fact_4_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (true) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project) copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not source_fact_0_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (true) then
  if exists (select from (select source_fact_3_parties as parties where source_fact_3_required union all select source_fact_4_parties as parties where source_fact_4_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_3_parties as parties where source_fact_3_required union all select source_fact_4_parties as parties where source_fact_4_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_3_parties as parties where source_fact_3_required union all select source_fact_4_parties as parties where source_fact_4_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_0_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 1 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_0_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_3_parties as parties where source_fact_3_required union all select source_fact_4_parties as parties where source_fact_4_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_3_parties as parties where source_fact_3_required union all select source_fact_4_parties as parties where source_fact_4_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_3_parties as parties where source_fact_3_required union all select source_fact_4_parties as parties where source_fact_4_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 1 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_0_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 1 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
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
return new;
end
$$;
revoke all on function public.broadcasts_row_security_stamp() from public;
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
source_fact_31_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_2_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_32_exists boolean := false;
source_fact_38_exists boolean := false;
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_fact_34_required boolean := false; source_fact_34_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_6_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_7_present boolean := false;
source_fact_45_present boolean := false; source_fact_45_project text; source_fact_45_owner text; source_fact_45_parties text[];
source_8_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_9_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_10_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_17_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];
source_11_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_12_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_30_exists boolean := false;
source_13_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_15_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_fact_41_required boolean := false; source_fact_41_parties text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_16_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_fact_42_required boolean := false; source_fact_42_parties text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_18_values text[] := '{}'::text[];
source_fact_33_exists boolean := false;
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];
source_fact_44_required boolean := false; source_fact_44_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null) or old.target_project_keys is null; end if;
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
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_12_values, source_fact_31_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') and (t.to_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_19_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_13_values, source_fact_32_exists, source_fact_38_exists, source_fact_39_required, source_fact_39_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_values, source_fact_20_exists, source_fact_34_required, source_fact_34_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_2_values, source_fact_21_exists, source_fact_35_required, source_fact_35_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_5_present, source_fact_5_values, source_fact_24_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_6_present, source_fact_6_values, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id)) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.comment_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_45.present, false), source_home_45.project, source_home_45.owner, source_home_45.parties into source_7_present, source_fact_45_present, source_fact_45_project, source_fact_45_owner, source_fact_45_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_45 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_8_present, source_fact_3_values, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_9_present, source_fact_4_values, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_10_present, source_fact_9_values, source_fact_17_values, source_fact_28_exists, source_fact_43_required, source_fact_43_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_10_values, source_fact_29_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_12_present, source_fact_11_values, source_fact_30_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_7_values, source_fact_15_values, source_fact_26_exists, source_fact_36_required, source_fact_36_parties, source_fact_41_required, source_fact_41_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_14_present, source_fact_8_values, source_fact_16_values, source_fact_27_exists, source_fact_37_required, source_fact_37_parties, source_fact_42_required, source_fact_42_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_15_present, source_fact_14_values, source_fact_18_values, source_fact_33_exists, source_fact_40_required, source_fact_40_parties, source_fact_44_required, source_fact_44_parties;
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
select * into k from (select home.project as key_project_key, case when not (not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_38_exists union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_38_exists union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_38_exists union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_45_project)::text as project, (source_fact_45_owner)::text as owner, (source_fact_45_parties)::text[] as parties where source_fact_45_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.comment_block_refs_row_security_stamp() from public;
create or replace function public.delivery_intents_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.delivery_intents%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_2_present boolean := false; source_fact_2_project text; source_fact_2_owner text; source_fact_2_parties text[];
source_1_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_3_present boolean := false; source_fact_3_project text; source_fact_3_owner text; source_fact_3_parties text[];
source_fact_4_values text[] := '{}'::text[];
source_fact_5_required boolean := false; source_fact_5_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.post_kind is distinct from old.post_kind or new.post_id is distinct from old.post_id); copy_replacing := (new.post_kind is distinct from old.post_kind or new.post_id is distinct from old.post_id); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.post_kind = 'comment') and (t.post_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id = t.post_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.post_id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_2.present, false), source_home_2.project, source_home_2.owner, source_home_2.parties into source_0_present, source_fact_0_exists, source_fact_2_present, source_fact_2_project, source_fact_2_owner, source_fact_2_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_2 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.post_kind in ('message', 'broadcast')) and (t.post_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.messages p where (p.id = t.post_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.post_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_1_exists, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties, source_fact_4_values, source_fact_5_required, source_fact_5_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_4_values) as project) copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_0_exists and not source_fact_1_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select source_fact_5_parties as parties where source_fact_5_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_5_parties as parties where source_fact_5_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_5_parties as parties where source_fact_5_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_0_exists and not source_fact_1_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties where source_fact_2_present union all select 1 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_0_exists and not source_fact_1_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_4_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_5_parties as parties where source_fact_5_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_5_parties as parties where source_fact_5_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_5_parties as parties where source_fact_5_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties where source_fact_2_present union all select 1 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_0_exists and not source_fact_1_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties ) homes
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
revoke all on function public.delivery_intents_row_security_stamp() from public;
create or replace function public.embedding_window_states_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.embedding_window_states%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_7_present boolean := false; source_fact_7_project text; source_fact_7_owner text; source_fact_7_parties text[];
source_1_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_8_present boolean := false; source_fact_8_project text; source_fact_8_owner text; source_fact_8_parties text[];
source_2_present boolean := false;
source_fact_5_exists boolean := false;
source_fact_11_present boolean := false; source_fact_11_project text; source_fact_11_owner text; source_fact_11_parties text[];
source_3_present boolean := false;
source_fact_3_exists boolean := false;
source_fact_9_present boolean := false; source_fact_9_project text; source_fact_9_owner text; source_fact_9_parties text[];
source_4_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_10_present boolean := false; source_fact_10_project text; source_fact_10_owner text; source_fact_10_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if true then
if (t.kind = 'issue') and (t.owner_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.owner_key) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_7.present, false), source_home_7.project, source_home_7.owner, source_home_7.parties into source_0_present, source_fact_1_exists, source_fact_7_present, source_fact_7_project, source_fact_7_owner, source_fact_7_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_7 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.owner_key is distinct from old.owner_key)) then
if (t.kind = 'document_block') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.owner_key is distinct from old.owner_key) then
    perform 1 from public.artifacts p where (p.id::text = split_part(t.owner_key, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = split_part(t.owner_key, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_8.present, false), source_home_8.project, source_home_8.owner, source_home_8.parties into source_1_present, source_fact_2_exists, source_fact_8_present, source_fact_8_project, source_fact_8_owner, source_fact_8_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_8 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.owner_key is distinct from old.owner_key)) then
if (t.kind = 'ask_part') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.owner_key is distinct from old.owner_key) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_11.present, false), source_home_11.project, source_home_11.owner, source_home_11.parties into source_2_present, source_fact_5_exists, source_fact_11_present, source_fact_11_project, source_fact_11_owner, source_fact_11_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_11 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.owner_key is distinct from old.owner_key)) then
if (t.kind = 'comment_block') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.owner_key is distinct from old.owner_key) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_9.present, false), source_home_9.project, source_home_9.owner, source_home_9.parties into source_3_present, source_fact_3_exists, source_fact_9_present, source_fact_9_project, source_fact_9_owner, source_fact_9_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_9 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.owner_key is distinct from old.owner_key)) then
if (t.kind = 'message_block') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.owner_key is distinct from old.owner_key) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_10.present, false), source_home_10.project, source_home_10.owner, source_home_10.parties into source_4_present, source_fact_0_values, source_fact_4_exists, source_fact_6_required, source_fact_6_parties, source_fact_10_present, source_fact_10_project, source_fact_10_owner, source_fact_10_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_10 on true;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (not (exists (select from public.issues p where t.kind = 'issue' and p.key = t.owner_key) or exists (select from public.artifacts p where t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1)) or exists (select from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) or exists (select from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) or exists (select from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (not (exists (select from public.issues p where t.kind = 'issue' and p.key = t.owner_key) or exists (select from public.artifacts p where t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1)) or exists (select from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) or exists (select from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) or exists (select from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present union all select 1 as place, (source_fact_8_project)::text as project, (source_fact_8_owner)::text as owner, (source_fact_8_parties)::text[] as parties where source_fact_8_present union all select 2 as place, (source_fact_9_project)::text as project, (source_fact_9_owner)::text as owner, (source_fact_9_parties)::text[] as parties where source_fact_9_present union all select 3 as place, (source_fact_10_project)::text as project, (source_fact_10_owner)::text as owner, (source_fact_10_parties)::text[] as parties where source_fact_10_present union all select 4 as place, (source_fact_11_project)::text as project, (source_fact_11_owner)::text as owner, (source_fact_11_parties)::text[] as parties where source_fact_11_present union all select 5 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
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
revoke all on function public.embedding_window_states_row_security_stamp() from public;
create or replace function public.embeddings_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.embeddings%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_7_present boolean := false; source_fact_7_project text; source_fact_7_owner text; source_fact_7_parties text[];
source_1_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_8_present boolean := false; source_fact_8_project text; source_fact_8_owner text; source_fact_8_parties text[];
source_2_present boolean := false;
source_fact_5_exists boolean := false;
source_fact_11_present boolean := false; source_fact_11_project text; source_fact_11_owner text; source_fact_11_parties text[];
source_3_present boolean := false;
source_fact_3_exists boolean := false;
source_fact_9_present boolean := false; source_fact_9_project text; source_fact_9_owner text; source_fact_9_parties text[];
source_4_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_10_present boolean := false; source_fact_10_project text; source_fact_10_owner text; source_fact_10_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if true then
if (t.kind = 'issue') and (t.id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.id) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_7.present, false), source_home_7.project, source_home_7.owner, source_home_7.parties into source_0_present, source_fact_1_exists, source_fact_7_present, source_fact_7_project, source_fact_7_owner, source_fact_7_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_7 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'document_block') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.artifacts p where (p.id::text = split_part(t.id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = split_part(t.id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_8.present, false), source_home_8.project, source_home_8.owner, source_home_8.parties into source_1_present, source_fact_2_exists, source_fact_8_present, source_fact_8_project, source_fact_8_owner, source_fact_8_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_8 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'ask_part') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_11.present, false), source_home_11.project, source_home_11.owner, source_home_11.parties into source_2_present, source_fact_5_exists, source_fact_11_present, source_fact_11_project, source_fact_11_owner, source_fact_11_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_11 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'comment_block') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_9.present, false), source_home_9.project, source_home_9.owner, source_home_9.parties into source_3_present, source_fact_3_exists, source_fact_9_present, source_fact_9_project, source_fact_9_owner, source_fact_9_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_9 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'message_block') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_10.present, false), source_home_10.project, source_home_10.owner, source_home_10.parties into source_4_present, source_fact_0_values, source_fact_4_exists, source_fact_6_required, source_fact_6_parties, source_fact_10_present, source_fact_10_project, source_fact_10_owner, source_fact_10_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_10 on true;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (not (exists (select from public.issues p where t.kind = 'issue' and p.key = t.id) or exists (select from public.artifacts p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1)) or exists (select from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) or exists (select from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) or exists (select from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (not (exists (select from public.issues p where t.kind = 'issue' and p.key = t.id) or exists (select from public.artifacts p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1)) or exists (select from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) or exists (select from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) or exists (select from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present union all select 1 as place, (source_fact_8_project)::text as project, (source_fact_8_owner)::text as owner, (source_fact_8_parties)::text[] as parties where source_fact_8_present union all select 2 as place, (source_fact_9_project)::text as project, (source_fact_9_owner)::text as owner, (source_fact_9_parties)::text[] as parties where source_fact_9_present union all select 3 as place, (source_fact_10_project)::text as project, (source_fact_10_owner)::text as owner, (source_fact_10_parties)::text[] as parties where source_fact_10_present union all select 4 as place, (source_fact_11_project)::text as project, (source_fact_11_owner)::text as owner, (source_fact_11_parties)::text[] as parties where source_fact_11_present union all select 5 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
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
revoke all on function public.embeddings_row_security_stamp() from public;
create or replace function public.events_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare
  t public.events%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_19_exists boolean := false;
source_fact_54_present boolean := false; source_fact_54_project text; source_fact_54_owner text; source_fact_54_parties text[];
source_1_present boolean := false;
source_fact_17_exists boolean := false;
source_fact_52_present boolean := false; source_fact_52_project text; source_fact_52_owner text; source_fact_52_parties text[];
source_2_present boolean := false;
source_fact_18_exists boolean := false;
source_fact_53_present boolean := false; source_fact_53_project text; source_fact_53_owner text; source_fact_53_parties text[];
source_3_present boolean := false;
source_fact_20_exists boolean := false;
source_fact_55_present boolean := false; source_fact_55_project text; source_fact_55_owner text; source_fact_55_parties text[];
source_4_present boolean := false;
source_fact_23_exists boolean := false;
source_fact_59_values text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_27_exists boolean := false;
source_fact_28_required boolean := false; source_fact_28_parties text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_22_exists boolean := false;
source_fact_57_present boolean := false; source_fact_57_project text; source_fact_57_owner text; source_fact_57_parties text[];
source_7_present boolean := false;
source_fact_21_exists boolean := false;
source_fact_56_present boolean := false; source_fact_56_project text; source_fact_56_owner text; source_fact_56_parties text[];
source_8_present boolean := false;
source_fact_14_exists boolean := false;
source_fact_49_present boolean := false; source_fact_49_project text; source_fact_49_owner text; source_fact_49_parties text[];
source_9_present boolean := false;
source_fact_15_exists boolean := false;
source_fact_50_present boolean := false; source_fact_50_project text; source_fact_50_owner text; source_fact_50_parties text[];
source_10_present boolean := false;
source_fact_16_exists boolean := false;
source_fact_51_present boolean := false; source_fact_51_project text; source_fact_51_owner text; source_fact_51_parties text[];
source_fact_58_values text[] := '{}'::text[];
source_fact_64_required boolean := false; source_fact_64_parties text[] := '{}'::text[];
source_11_present boolean := false;
source_fact_26_exists boolean := false;
source_fact_62_values text[] := '{}'::text[];
source_fact_63_values text[] := '{}'::text[];
source_fact_67_required boolean := false; source_fact_67_parties text[] := '{}'::text[];
source_fact_68_required boolean := false; source_fact_68_parties text[] := '{}'::text[];
source_12_present boolean := false;
source_fact_24_exists boolean := false;
source_fact_60_values text[] := '{}'::text[];
source_fact_65_required boolean := false; source_fact_65_parties text[] := '{}'::text[];
source_13_present boolean := false;
source_fact_25_exists boolean := false;
source_fact_61_values text[] := '{}'::text[];
source_fact_66_required boolean := false; source_fact_66_parties text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_31_required boolean := false; source_fact_31_parties text[] := '{}'::text[];
source_fact_35_exists boolean := false;
source_fact_39_exists boolean := false;
source_fact_43_exists boolean := false;
source_fact_47_exists boolean := false;
source_15_present boolean := false;
source_fact_3_exists boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_13_exists boolean := false;
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_fact_36_exists boolean := false;
source_fact_40_exists boolean := false;
source_fact_44_exists boolean := false;
source_fact_48_exists boolean := false;
source_16_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_29_required boolean := false; source_fact_29_parties text[] := '{}'::text[];
source_fact_33_exists boolean := false;
source_fact_37_exists boolean := false;
source_fact_41_exists boolean := false;
source_fact_45_exists boolean := false;
source_17_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_30_required boolean := false; source_fact_30_parties text[] := '{}'::text[];
source_fact_34_exists boolean := false;
source_fact_38_exists boolean := false;
source_fact_42_exists boolean := false;
source_fact_46_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := (new.actor is distinct from old.actor or new.payload is distinct from old.payload or new.type is distinct from old.type or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id or new.project_key is distinct from old.project_key or new.writer_origin is distinct from old.writer_origin or new.writer_person is distinct from old.writer_person or new.writer_project is distinct from old.writer_project or new.writer_recorded is distinct from old.writer_recorded); copy_replacing := false; was_unfilled := ((old.subject_project is null and old.owner is null) or old.target_project_keys is null) or old.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and (old.source_rule_required is null or old.words_unread is null) or '*' = any(old.target_project_keys); end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) and (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) then
  perform 1 from public.agent_sessions named where named.id = (t.payload ->> 'session_id') for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext((t.payload ->> 'session_id')));
  end if;
end if;
if tg_op = 'INSERT' or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.payload ->> 'repo') || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(case when t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then jsonb_build_array(t.payload -> 'number') when t.type = 'merge_window.stack_lending_changed' then jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender') else '[]'::jsonb end) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.payload ->> 'repo') and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if tg_op = 'INSERT' or replacing then
  new.writer_origin := null;
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.actor)->>'project';
    new.writer_person := case when (t.actor)->>'kind' = 'user' then (t.actor)->>'id' end;
    new.writer_recorded := false;
  end if;
else
  new.writer_origin := old.writer_origin;
end if;
t := new;
if tg_op = 'INSERT' or replacing or was_unfilled or new.writer_project_known is null then
  select * into recorded_writer from public.dispatch_writer_keys((t.actor)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text, (null::text)::text, t.writer_origin);
end if;
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := recorded_writer.writer_project;
  new.writer_project_known := recorded_writer.writer_project_known;
  new.recipient_project := recorded_writer.recipient_project;
end if;
t := new;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if (t.project_key) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project_key) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_54.present, false), source_home_54.project, source_home_54.owner, source_home_54.parties into source_0_present, source_fact_19_exists, source_fact_54_present, source_fact_54_project, source_fact_54_owner, source_fact_54_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_54 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if (t.type in ('child.added', 'child.status', 'child.removed')) and (t.payload ->> 'child_key') is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.payload ->> 'child_key') order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_52.present, false), source_home_52.project, source_home_52.owner, source_home_52.parties into source_1_present, source_fact_17_exists, source_fact_52_present, source_fact_52_project, source_fact_52_owner, source_fact_52_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_52 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if (t.type in ('step.recorded', 'plan.recorded')) and (t.payload ->> 'issue') is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.payload ->> 'issue') order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_53.present, false), source_home_53.project, source_home_53.owner, source_home_53.parties into source_2_present, source_fact_18_exists, source_fact_53_present, source_fact_53_project, source_fact_53_owner, source_fact_53_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_53 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_55.present, false), source_home_55.project, source_home_55.owner, source_home_55.parties into source_3_present, source_fact_20_exists, source_fact_55_present, source_fact_55_project, source_fact_55_owner, source_fact_55_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_55 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if (t.type in ('result.recorded', 'result.retracted')) and (t.payload ->> 'issue') is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.payload ->> 'issue') order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), array(select (p.project_key)::text from source_rows p) into source_4_present, source_fact_23_exists, source_fact_59_values;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'user_agent_state.updated') and ((t.payload ->> 'session_id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.agent_sessions p where (p.id = (t.payload ->> 'session_id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = (t.payload ->> 'session_id')) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_5_present, source_fact_4_values, source_fact_9_exists, source_fact_27_exists, source_fact_28_required, source_fact_28_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type = 'references.published') and (t.payload ->> 'artifact_id') is not null and (t.payload ->> 'version') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.artifact_versions p where (p.artifact_id::text = t.payload ->> 'artifact_id') and (p.artifact_id = (case when (t.payload ->> 'artifact_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'artifact_id')::uuid end)) and (p.number::text = t.payload ->> 'version') and (p.number = (case when (t.payload ->> 'version') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'version')::bigint end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.artifact_versions p where (p.artifact_id::text = t.payload ->> 'artifact_id') and (p.artifact_id = (case when (t.payload ->> 'artifact_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'artifact_id')::uuid end)) and (p.number::text = t.payload ->> 'version') and (p.number = (case when (t.payload ->> 'version') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'version')::bigint end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), coalesce(source_home_57.present, false), source_home_57.project, source_home_57.owner, source_home_57.parties into source_6_present, source_fact_22_exists, source_fact_57_present, source_fact_57_project, source_fact_57_owner, source_fact_57_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_57 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) and (p.session_id is null) and (p.project_key is not null) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) and (p.session_id is null) and (p.project_key is not null) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_56.present, false), source_home_56.project, source_home_56.owner, source_home_56.parties into source_7_present, source_fact_21_exists, source_fact_56_present, source_fact_56_project, source_fact_56_owner, source_fact_56_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_56 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type like 'ask.%') and (coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.asks p where (p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_49.present, false), source_home_49.project, source_home_49.owner, source_home_49.parties into source_8_present, source_fact_14_exists, source_fact_49_present, source_fact_49_project, source_fact_49_owner, source_fact_49_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_49 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type like 'comment.%') and (coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_50.present, false), source_home_50.project, source_home_50.owner, source_home_50.parties into source_9_present, source_fact_15_exists, source_fact_50_present, source_fact_50_project, source_fact_50_owner, source_fact_50_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_50 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type like 'message.%') and (coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.messages p where (p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), coalesce(source_home_51.present, false), source_home_51.project, source_home_51.owner, source_home_51.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_10_present, source_fact_16_exists, source_fact_51_present, source_fact_51_project, source_fact_51_owner, source_fact_51_parties, source_fact_58_values, source_fact_64_required, source_fact_64_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_51 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.events p where (p.id = case when t.type = 'role.undelivered' and t.payload ->> 'event_id' ~ '^[0-9]{1,18}$' then (t.payload ->> 'event_id')::bigint end) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.events p where (p.id = case when t.type = 'role.undelivered' and t.payload ->> 'event_id' ~ '^[0-9]{1,18}$' then (t.payload ->> 'event_id')::bigint end) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), array(select (p.subject_project)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_11_present, source_fact_26_exists, source_fact_62_values, source_fact_63_values, source_fact_67_required, source_fact_67_parties, source_fact_68_required, source_fact_68_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing) and (t.type = 'role.undelivered') and not source_11_present then
  raise exception 'the named parent of events is missing' using errcode = 'foreign_key_violation';
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type = 'message.delivery') and (t.payload ->> 'message_id') is not null and (t.payload ->> 'attempt') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.message_deliveries p where (p.message_id::text = t.payload ->> 'message_id') and (p.message_id = (case when (t.payload ->> 'message_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'message_id')::uuid end)) and (p.attempt::text = t.payload ->> 'attempt') order by p.message_id, p.attempt for key share;
  end if;
  with source_rows as materialized (select p.owner, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.message_deliveries p where (p.message_id::text = t.payload ->> 'message_id') and (p.message_id = (case when (t.payload ->> 'message_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'message_id')::uuid end)) and (p.attempt::text = t.payload ->> 'attempt') order by p.message_id, p.attempt) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_12_present, source_fact_24_exists, source_fact_60_values, source_fact_65_required, source_fact_65_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type = 'comment.delivery') and (t.payload ->> 'comment_id') is not null and (t.payload ->> 'attempt') is not null and (t.payload ->> 'target') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comment_deliveries p where (p.comment_id::text = t.payload ->> 'comment_id') and (p.comment_id = (case when (t.payload ->> 'comment_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'comment_id')::uuid end)) and (p.attempt::text = t.payload ->> 'attempt') and (p.target = t.payload ->> 'target') order by p.comment_id, p.target, p.attempt for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comment_deliveries p where (p.comment_id::text = t.payload ->> 'comment_id') and (p.comment_id = (case when (t.payload ->> 'comment_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'comment_id')::uuid end)) and (p.attempt::text = t.payload ->> 'attempt') and (p.target = t.payload ->> 'target') order by p.comment_id, p.target, p.attempt) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_25_exists, source_fact_61_values, source_fact_66_required, source_fact_66_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) and (t.payload ->> 'number') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.pull_request_items p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (p.repo = lower(t.payload ->> 'repo')) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (p.repo = lower(t.payload ->> 'repo')) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_14_present, source_fact_2_exists, source_fact_7_values, source_fact_12_exists, source_fact_31_required, source_fact_31_parties, source_fact_35_exists, source_fact_39_exists, source_fact_43_exists, source_fact_47_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'merge_window.stack_lending_changed') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.payload ->> 'repo')) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.payload ->> 'repo')) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_15_present, source_fact_3_exists, source_fact_8_values, source_fact_13_exists, source_fact_32_required, source_fact_32_parties, source_fact_36_exists, source_fact_40_exists, source_fact_44_exists, source_fact_48_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'deploy.written') and (t.payload ->> 'id') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.deploys p where (p.id::text = t.payload ->> 'id') and (p.id = (case when (t.payload ->> 'id') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'id')::bigint end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.deploys p where (p.id::text = t.payload ->> 'id') and (p.id = (case when (t.payload ->> 'id') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'id')::bigint end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_16_present, source_fact_0_exists, source_fact_5_values, source_fact_10_exists, source_fact_29_required, source_fact_29_parties, source_fact_33_exists, source_fact_37_exists, source_fact_41_exists, source_fact_45_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'deploy.recorded') and (t.payload ->> 'program') is not null and (t.payload ->> 'commit') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.deploys p where (lower(p.repo) = lower(t.payload ->> 'repo')) and (p.program = t.payload ->> 'program') and (p.commit_sha = t.payload ->> 'commit') order by p.id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.deploys p where (lower(p.repo) = lower(t.payload ->> 'repo')) and (p.program = t.payload ->> 'program') and (p.commit_sha = t.payload ->> 'commit') order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_17_present, source_fact_1_exists, source_fact_6_values, source_fact_11_exists, source_fact_30_required, source_fact_30_parties, source_fact_34_exists, source_fact_38_exists, source_fact_42_exists, source_fact_46_exists;
end if;
end if;
copy_pending := ('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_58_values) as project union all select unnest(source_fact_59_values) as project union all select unnest(source_fact_58_values) as project union all select unnest(source_fact_60_values) as project union all select unnest(source_fact_61_values) as project union all select unnest(source_fact_62_values) as project union all select unnest(source_fact_63_values) as project) copied where project is not null and project <> '' order by project);
  if not (not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_16_exists and not source_fact_16_exists and not source_fact_23_exists and not source_fact_16_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_26_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_65_parties as parties where source_fact_65_required union all select source_fact_66_parties as parties where source_fact_66_required union all select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_65_parties as parties where source_fact_65_required union all select source_fact_66_parties as parties where source_fact_66_required union all select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_65_parties as parties where source_fact_65_required union all select source_fact_66_parties as parties where source_fact_66_required union all select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_16_exists and not source_fact_16_exists and not source_fact_23_exists and not source_fact_16_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_26_exists))) and not (exists (select from (select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '*'::text as project where ((t.issue_key is null and t.artifact_id is null and t.project_key is null and t.type <> all (array['access_group.changed', 'github_repository.invalidated', 'message.accepted', 'message.answered', 'message.created', 'message.deleted', 'message.delivery', 'message.edited', 'message.withdrawn', 'plan.recorded', 'priority.updated', 'references.published', 'step.recorded', 'user_agent_state.updated'])) or t.type = 'merge_bot.group_recorded') union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '*'::text as project where ((t.issue_key is null and t.artifact_id is null and t.project_key is null and t.type <> all (array['access_group.changed', 'github_repository.invalidated', 'message.accepted', 'message.answered', 'message.created', 'message.deleted', 'message.delivery', 'message.edited', 'message.withdrawn', 'plan.recorded', 'priority.updated', 'references.published', 'step.recorded', 'user_agent_state.updated'])) or t.type = 'merge_bot.group_recorded') union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_27_exists union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_27_exists union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_27_exists union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when not (t.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) or (source_fact_41_exists or source_fact_42_exists or source_fact_43_exists or source_fact_44_exists) then null::boolean else not (source_fact_0_exists or source_fact_1_exists or source_fact_2_exists or source_fact_3_exists) or (source_fact_33_exists or source_fact_34_exists or source_fact_35_exists or source_fact_36_exists) or exists (select from jsonb_array_elements(case when t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then jsonb_build_array(t.payload -> 'number') when t.type = 'merge_window.stack_lending_changed' then jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender') else '[]'::jsonb end) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.payload ->> 'repo') and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when not (t.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) or (source_fact_45_exists or source_fact_46_exists or source_fact_47_exists or source_fact_48_exists) then null::boolean else (source_fact_37_exists or source_fact_38_exists or source_fact_39_exists or source_fact_40_exists) or exists (select from jsonb_array_elements(case when t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then jsonb_build_array(t.payload -> 'number') when t.type = 'merge_window.stack_lending_changed' then jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender') else '[]'::jsonb end) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.payload ->> 'repo') and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or (t.type = 'deploy.written') and not source_fact_0_exists or (t.type = 'deploy.recorded') and not source_fact_1_exists end as key_words_unread, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_49_project)::text as project, (source_fact_49_owner)::text as owner, (source_fact_49_parties)::text[] as parties, (case when source_fact_49_project is null and source_fact_49_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_49_project is null and source_fact_49_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_49_present union all select 1 as place, (source_fact_50_project)::text as project, (source_fact_50_owner)::text as owner, (source_fact_50_parties)::text[] as parties, (case when source_fact_50_project is null and source_fact_50_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_50_project is null and source_fact_50_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_50_present union all select 2 as place, (source_fact_51_project)::text as project, (source_fact_51_owner)::text as owner, (source_fact_51_parties)::text[] as parties, (case when source_fact_51_project is null and source_fact_51_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_51_project is null and source_fact_51_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_51_present union all select 3 as place, (source_fact_52_project)::text as project, (source_fact_52_owner)::text as owner, (source_fact_52_parties)::text[] as parties, (case when source_fact_52_project is null and source_fact_52_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_52_project is null and source_fact_52_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_52_present union all select 4 as place, (source_fact_53_project)::text as project, (source_fact_53_owner)::text as owner, (source_fact_53_parties)::text[] as parties, (case when source_fact_53_project is null and source_fact_53_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_53_project is null and source_fact_53_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_53_present union all select 5 as place, (source_fact_54_project)::text as project, (source_fact_54_owner)::text as owner, (source_fact_54_parties)::text[] as parties, (case when source_fact_54_project is null and source_fact_54_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_54_project is null and source_fact_54_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_54_present union all select 6 as place, (source_fact_55_project)::text as project, (source_fact_55_owner)::text as owner, (source_fact_55_parties)::text[] as parties, (case when source_fact_55_project is null and source_fact_55_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_55_project is null and source_fact_55_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_55_present union all select 7 as place, (source_fact_56_project)::text as project, (source_fact_56_owner)::text as owner, (source_fact_56_parties)::text[] as parties, (case when source_fact_56_project is null and source_fact_56_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_56_project is null and source_fact_56_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_56_present union all select 8 as place, (source_fact_57_project)::text as project, (source_fact_57_owner)::text as owner, (source_fact_57_parties)::text[] as parties, (case when source_fact_57_project is null and source_fact_57_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_57_project is null and source_fact_57_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_57_present union all select 9 as place, (source_fact_51_project)::text as project, (source_fact_51_owner)::text as owner, (source_fact_51_parties)::text[] as parties, (case when source_fact_51_project is null and source_fact_51_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_51_project is null and source_fact_51_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_51_present union all select 10 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 11 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_16_exists and not source_fact_16_exists and not source_fact_23_exists and not source_fact_16_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_26_exists))) and not (exists (select from (select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '*'::text as project where ((t.issue_key is null and t.artifact_id is null and t.project_key is null and t.type <> all (array['access_group.changed', 'github_repository.invalidated', 'message.accepted', 'message.answered', 'message.created', 'message.deleted', 'message.delivery', 'message.edited', 'message.withdrawn', 'plan.recorded', 'priority.updated', 'references.published', 'step.recorded', 'user_agent_state.updated'])) or t.type = 'merge_bot.group_recorded') union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_58_values) as project union all select unnest(source_fact_59_values) as project union all select unnest(source_fact_58_values) as project union all select unnest(source_fact_60_values) as project union all select unnest(source_fact_61_values) as project union all select unnest(source_fact_62_values) as project union all select unnest(source_fact_63_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '*'::text as project where ((t.issue_key is null and t.artifact_id is null and t.project_key is null and t.type <> all (array['access_group.changed', 'github_repository.invalidated', 'message.accepted', 'message.answered', 'message.created', 'message.deleted', 'message.delivery', 'message.edited', 'message.withdrawn', 'plan.recorded', 'priority.updated', 'references.published', 'step.recorded', 'user_agent_state.updated'])) or t.type = 'merge_bot.group_recorded') union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_58_values) as project union all select unnest(source_fact_59_values) as project union all select unnest(source_fact_58_values) as project union all select unnest(source_fact_60_values) as project union all select unnest(source_fact_61_values) as project union all select unnest(source_fact_62_values) as project union all select unnest(source_fact_63_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_27_exists union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_65_parties as parties where source_fact_65_required union all select source_fact_66_parties as parties where source_fact_66_required union all select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_27_exists union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_65_parties as parties where source_fact_65_required union all select source_fact_66_parties as parties where source_fact_66_required union all select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_27_exists union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_65_parties as parties where source_fact_65_required union all select source_fact_66_parties as parties where source_fact_66_required union all select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when not (t.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) or (source_fact_41_exists or source_fact_42_exists or source_fact_43_exists or source_fact_44_exists) then null::boolean else not (source_fact_0_exists or source_fact_1_exists or source_fact_2_exists or source_fact_3_exists) or (source_fact_33_exists or source_fact_34_exists or source_fact_35_exists or source_fact_36_exists) or exists (select from jsonb_array_elements(case when t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then jsonb_build_array(t.payload -> 'number') when t.type = 'merge_window.stack_lending_changed' then jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender') else '[]'::jsonb end) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.payload ->> 'repo') and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when not (t.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) or (source_fact_45_exists or source_fact_46_exists or source_fact_47_exists or source_fact_48_exists) then null::boolean else (source_fact_37_exists or source_fact_38_exists or source_fact_39_exists or source_fact_40_exists) or exists (select from jsonb_array_elements(case when t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then jsonb_build_array(t.payload -> 'number') when t.type = 'merge_window.stack_lending_changed' then jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender') else '[]'::jsonb end) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.payload ->> 'repo') and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or (t.type = 'deploy.written') and not source_fact_0_exists or (t.type = 'deploy.recorded') and not source_fact_1_exists end as key_words_unread, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_49_project)::text as project, (source_fact_49_owner)::text as owner, (source_fact_49_parties)::text[] as parties, (case when source_fact_49_project is null and source_fact_49_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_49_project is null and source_fact_49_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_49_present union all select 1 as place, (source_fact_50_project)::text as project, (source_fact_50_owner)::text as owner, (source_fact_50_parties)::text[] as parties, (case when source_fact_50_project is null and source_fact_50_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_50_project is null and source_fact_50_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_50_present union all select 2 as place, (source_fact_51_project)::text as project, (source_fact_51_owner)::text as owner, (source_fact_51_parties)::text[] as parties, (case when source_fact_51_project is null and source_fact_51_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_51_project is null and source_fact_51_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_51_present union all select 3 as place, (source_fact_52_project)::text as project, (source_fact_52_owner)::text as owner, (source_fact_52_parties)::text[] as parties, (case when source_fact_52_project is null and source_fact_52_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_52_project is null and source_fact_52_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_52_present union all select 4 as place, (source_fact_53_project)::text as project, (source_fact_53_owner)::text as owner, (source_fact_53_parties)::text[] as parties, (case when source_fact_53_project is null and source_fact_53_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_53_project is null and source_fact_53_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_53_present union all select 5 as place, (source_fact_54_project)::text as project, (source_fact_54_owner)::text as owner, (source_fact_54_parties)::text[] as parties, (case when source_fact_54_project is null and source_fact_54_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_54_project is null and source_fact_54_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_54_present union all select 6 as place, (source_fact_55_project)::text as project, (source_fact_55_owner)::text as owner, (source_fact_55_parties)::text[] as parties, (case when source_fact_55_project is null and source_fact_55_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_55_project is null and source_fact_55_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_55_present union all select 7 as place, (source_fact_56_project)::text as project, (source_fact_56_owner)::text as owner, (source_fact_56_parties)::text[] as parties, (case when source_fact_56_project is null and source_fact_56_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_56_project is null and source_fact_56_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_56_present union all select 8 as place, (source_fact_57_project)::text as project, (source_fact_57_owner)::text as owner, (source_fact_57_parties)::text[] as parties, (case when source_fact_57_project is null and source_fact_57_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_57_project is null and source_fact_57_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_57_present union all select 9 as place, (source_fact_51_project)::text as project, (source_fact_51_owner)::text as owner, (source_fact_51_parties)::text[] as parties, (case when source_fact_51_project is null and source_fact_51_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_51_project is null and source_fact_51_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_51_present union all select 10 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 11 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.subject_project := old.subject_project;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
t.target_project_keys := old.target_project_keys;
t.target_owner_required := old.target_owner_required;
t.target_parties := old.target_parties;
t.source_rule_required := old.source_rule_required;
t.words_unread := old.words_unread;
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (t.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) and t.source_rule_required is not null and t.words_unread is not null and not (source_fact_0_exists or source_fact_1_exists or source_fact_2_exists or source_fact_3_exists) then t.target_project_keys else case when (not (not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_16_exists and not source_fact_16_exists and not source_fact_23_exists and not source_fact_16_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_26_exists))) and not (exists (select from (select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '*'::text as project where ((t.issue_key is null and t.artifact_id is null and t.project_key is null and t.type <> all (array['access_group.changed', 'github_repository.invalidated', 'message.accepted', 'message.answered', 'message.created', 'message.deleted', 'message.delivery', 'message.edited', 'message.withdrawn', 'plan.recorded', 'priority.updated', 'references.published', 'step.recorded', 'user_agent_state.updated'])) or t.type = 'merge_bot.group_recorded') union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '*'::text as project where ((t.issue_key is null and t.artifact_id is null and t.project_key is null and t.type <> all (array['access_group.changed', 'github_repository.invalidated', 'message.accepted', 'message.answered', 'message.created', 'message.deleted', 'message.delivery', 'message.edited', 'message.withdrawn', 'plan.recorded', 'priority.updated', 'references.published', 'step.recorded', 'user_agent_state.updated'])) or t.type = 'merge_bot.group_recorded') union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end end as key_target_project_keys, case when (t.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) and t.source_rule_required is not null and t.words_unread is not null and not (source_fact_0_exists or source_fact_1_exists or source_fact_2_exists or source_fact_3_exists) then t.target_owner_required else exists(select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_27_exists union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select t.copied_parties as parties where t.copied_owner_required) required) end as key_target_owner_required, case when (t.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) and t.source_rule_required is not null and t.words_unread is not null and not (source_fact_0_exists or source_fact_1_exists or source_fact_2_exists or source_fact_3_exists) then t.target_parties else array(select person from (select distinct unnest(parties) as person from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_27_exists union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_27_exists union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) end as key_target_parties, case when (t.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) and t.source_rule_required is not null and t.words_unread is not null and not (source_fact_0_exists or source_fact_1_exists or source_fact_2_exists or source_fact_3_exists) then t.source_rule_required else case when not (t.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) or (source_fact_41_exists or source_fact_42_exists or source_fact_43_exists or source_fact_44_exists) then null::boolean else not (source_fact_0_exists or source_fact_1_exists or source_fact_2_exists or source_fact_3_exists) or (source_fact_33_exists or source_fact_34_exists or source_fact_35_exists or source_fact_36_exists) or exists (select from jsonb_array_elements(case when t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then jsonb_build_array(t.payload -> 'number') when t.type = 'merge_window.stack_lending_changed' then jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender') else '[]'::jsonb end) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.payload ->> 'repo') and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end end as key_source_rule_required, case when (t.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) and t.source_rule_required is not null and t.words_unread is not null and not (source_fact_0_exists or source_fact_1_exists or source_fact_2_exists or source_fact_3_exists) then t.words_unread else case when not (t.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) or (source_fact_45_exists or source_fact_46_exists or source_fact_47_exists or source_fact_48_exists) then null::boolean else (source_fact_37_exists or source_fact_38_exists or source_fact_39_exists or source_fact_40_exists) or exists (select from jsonb_array_elements(case when t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then jsonb_build_array(t.payload -> 'number') when t.type = 'merge_window.stack_lending_changed' then jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender') else '[]'::jsonb end) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.payload ->> 'repo') and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or (t.type = 'deploy.written') and not source_fact_0_exists or (t.type = 'deploy.recorded') and not source_fact_1_exists end end as key_words_unread, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 1 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 3 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 4 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 5 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 6 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 7 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 8 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 9 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 10 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 11 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
return new;
end
$$;
revoke all on function public.events_row_security_stamp() from public;
create or replace function public.going_events_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.going_events%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_8_exists boolean := false;
source_fact_13_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_19_required boolean := false; source_fact_19_parties text[] := '{}'::text[];
source_2_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_16_exists boolean := false;
source_3_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_15_exists boolean := false;
source_4_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_6_values text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_required boolean := false; source_fact_20_parties text[] := '{}'::text[];
source_fact_21_required boolean := false; source_fact_21_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_18_required boolean := false; source_fact_18_parties text[] := '{}'::text[];
source_fact_22_present boolean := false; source_fact_22_project text; source_fact_22_owner text; source_fact_22_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.request_id is distinct from old.request_id or new.name is distinct from old.name or new.data is distinct from old.data); copy_replacing := (new.name is distinct from old.name or new.data -> 'kind' is distinct from old.data -> 'kind' or new.data -> 'id' is distinct from old.data -> 'id'); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
if tg_op = 'UPDATE' and copy_replacing then
  new.copied_project_keys := null;
  new.copied_owner_required := null;
  new.copied_parties := null;
end if;
t := new;
t := new;
if true then
if (t.name = 'item') and ((t.data ->> 'kind') = 'issue') and ((t.data ->> 'id')) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = (t.data ->> 'id')) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null), exists (select from source_rows p) into source_0_present, source_fact_1_values, source_fact_8_exists, source_fact_13_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name)) then
if (t.name = 'item') and ((t.data ->> 'kind') = 'document') and ((t.data ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) then
    perform 1 from public.artifacts p where (p.id::text = (t.data ->> 'id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = (t.data ->> 'id')) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_2_values, source_fact_9_exists, source_fact_14_exists, source_fact_19_required, source_fact_19_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name)) then
if (t.name = 'item') and ((t.data ->> 'kind') = 'ask') and ((t.data ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) then
    perform 1 from public.asks p where (p.id::text = (t.data ->> 'id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = (t.data ->> 'id')) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null), exists (select from source_rows p) into source_2_present, source_fact_4_values, source_fact_11_exists, source_fact_16_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name)) then
if (t.name = 'item') and ((t.data ->> 'kind') = 'comment') and ((t.data ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) then
    perform 1 from public.comments p where (p.id::text = (t.data ->> 'id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = (t.data ->> 'id')) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null), exists (select from source_rows p) into source_3_present, source_fact_3_values, source_fact_10_exists, source_fact_15_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name)) then
if (t.name = 'item') and ((t.data ->> 'kind') = 'message') and ((t.data ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) then
    perform 1 from public.messages p where (p.id::text = (t.data ->> 'id')) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = (t.data ->> 'id')) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_5_values, source_fact_6_values, source_fact_12_exists, source_fact_17_exists, source_fact_20_required, source_fact_20_parties, source_fact_21_required, source_fact_21_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id)) then
if (t.request_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id) then
    perform 1 from public.going_requests p where (p.id = t.request_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_requests p where (p.id = t.request_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_22.present, false), source_home_22.project, source_home_22.owner, source_home_22.parties into source_5_present, source_fact_0_values, source_fact_7_exists, source_fact_18_required, source_fact_18_parties, source_fact_22_present, source_fact_22_project, source_fact_22_owner, source_fact_22_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_22 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (true) and not source_5_present then
  raise exception 'the named parent of going_events is missing' using errcode = 'foreign_key_violation';
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) copied where project is not null and project <> '' order by project);
  if not ((not source_fact_8_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_12_exists) and (t.name <> 'item' or (source_fact_13_exists or source_fact_14_exists or source_fact_15_exists or source_fact_16_exists or source_fact_17_exists))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_7_exists and not source_fact_8_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_12_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_8_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_12_exists) and (t.name <> 'item' or (source_fact_13_exists or source_fact_14_exists or source_fact_15_exists or source_fact_16_exists or source_fact_17_exists)))) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_22_project)::text as project, (source_fact_22_owner)::text as owner, (source_fact_22_parties)::text[] as parties where source_fact_22_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_7_exists and not source_fact_8_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_12_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_8_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_12_exists) and (t.name <> 'item' or (source_fact_13_exists or source_fact_14_exists or source_fact_15_exists or source_fact_16_exists or source_fact_17_exists)))) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_22_project)::text as project, (source_fact_22_owner)::text as owner, (source_fact_22_parties)::text[] as parties where source_fact_22_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_7_exists and not source_fact_8_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_12_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_8_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_12_exists) and (t.name <> 'item' or (source_fact_13_exists or source_fact_14_exists or source_fact_15_exists or source_fact_16_exists or source_fact_17_exists)))) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_22_project)::text as project, (source_fact_22_owner)::text as owner, (source_fact_22_parties)::text[] as parties where source_fact_22_present) homes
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
revoke all on function public.going_events_row_security_stamp() from public;
create or replace function public.going_request_posts_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.going_request_posts%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_5_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_2_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_2_present boolean := false;
source_fact_9_present boolean := false; source_fact_9_project text; source_fact_9_owner text; source_fact_9_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.request_id is distinct from old.request_id or new.comment_id is distinct from old.comment_id or new.message_id is distinct from old.message_id); copy_replacing := (new.comment_id is distinct from old.comment_id or new.message_id is distinct from old.message_id); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
if tg_op = 'UPDATE' and copy_replacing then
  new.copied_project_keys := null;
  new.copied_owner_required := null;
  new.copied_parties := null;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id)) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.comment_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null), exists (select from source_rows p) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_5_exists;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.comment_id is not null) and not source_0_present then
  raise exception 'the named parent of going_request_posts is missing' using errcode = 'foreign_key_violation';
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id)) then
if (t.message_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) then
    perform 1 from public.messages p where (p.id = t.message_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.message_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_1_values, source_fact_2_values, source_fact_4_exists, source_fact_6_exists, source_fact_7_required, source_fact_7_parties, source_fact_8_required, source_fact_8_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.message_id is not null) and not source_1_present then
  raise exception 'the named parent of going_request_posts is missing' using errcode = 'foreign_key_violation';
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id)) then
if (t.request_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id) then
    perform 1 from public.going_requests p where (p.id = t.request_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.going_requests p where (p.id = t.request_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_9.present, false), source_home_9.project, source_home_9.owner, source_home_9.parties into source_2_present, source_fact_9_present, source_fact_9_project, source_fact_9_owner, source_fact_9_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_9 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (true) and not source_2_present then
  raise exception 'the named parent of going_request_posts is missing' using errcode = 'foreign_key_violation';
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project) copied where project is not null and project <> '' order by project);
  if not ((not source_fact_3_exists and not source_fact_4_exists and not source_fact_4_exists) and ((source_fact_5_exists or source_fact_6_exists))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_4_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_3_exists and not source_fact_4_exists and not source_fact_4_exists) and ((source_fact_5_exists or source_fact_6_exists)))) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_9_project)::text as project, (source_fact_9_owner)::text as owner, (source_fact_9_parties)::text[] as parties where source_fact_9_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_4_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_3_exists and not source_fact_4_exists and not source_fact_4_exists) and ((source_fact_5_exists or source_fact_6_exists)))) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_9_project)::text as project, (source_fact_9_owner)::text as owner, (source_fact_9_parties)::text[] as parties where source_fact_9_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_4_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_3_exists and not source_fact_4_exists and not source_fact_4_exists) and ((source_fact_5_exists or source_fact_6_exists)))) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_9_project)::text as project, (source_fact_9_owner)::text as owner, (source_fact_9_parties)::text[] as parties where source_fact_9_present) homes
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
revoke all on function public.going_request_posts_row_security_stamp() from public;
create or replace function public.going_request_sources_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.going_request_sources%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_8_exists boolean := false;
source_fact_13_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_19_required boolean := false; source_fact_19_parties text[] := '{}'::text[];
source_2_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_16_exists boolean := false;
source_3_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_15_exists boolean := false;
source_4_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_6_values text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_required boolean := false; source_fact_20_parties text[] := '{}'::text[];
source_fact_21_required boolean := false; source_fact_21_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_18_required boolean := false; source_fact_18_parties text[] := '{}'::text[];
source_fact_22_present boolean := false; source_fact_22_project text; source_fact_22_owner text; source_fact_22_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.request_id is distinct from old.request_id or new.kind is distinct from old.kind or new.item_id is distinct from old.item_id); copy_replacing := (new.kind is distinct from old.kind or new.item_id is distinct from old.item_id); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
if tg_op = 'UPDATE' and copy_replacing then
  new.copied_project_keys := null;
  new.copied_owner_required := null;
  new.copied_parties := null;
end if;
t := new;
t := new;
if true then
if (t.kind = 'issue') and (t.item_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.item_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null), exists (select from source_rows p) into source_0_present, source_fact_1_values, source_fact_8_exists, source_fact_13_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind)) then
if (t.kind = 'document') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) then
    perform 1 from public.artifacts p where (p.id::text = t.item_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = t.item_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_2_values, source_fact_9_exists, source_fact_14_exists, source_fact_19_required, source_fact_19_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind)) then
if (t.kind = 'ask') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) then
    perform 1 from public.asks p where (p.id::text = t.item_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.item_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null), exists (select from source_rows p) into source_2_present, source_fact_4_values, source_fact_11_exists, source_fact_16_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind)) then
if (t.kind = 'comment') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) then
    perform 1 from public.comments p where (p.id::text = t.item_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.item_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null), exists (select from source_rows p) into source_3_present, source_fact_3_values, source_fact_10_exists, source_fact_15_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind)) then
if (t.kind = 'message') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) then
    perform 1 from public.messages p where (p.id::text = t.item_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.item_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_5_values, source_fact_6_values, source_fact_12_exists, source_fact_17_exists, source_fact_20_required, source_fact_20_parties, source_fact_21_required, source_fact_21_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id)) then
if (t.request_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id) then
    perform 1 from public.going_requests p where (p.id = t.request_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_requests p where (p.id = t.request_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_22.present, false), source_home_22.project, source_home_22.owner, source_home_22.parties into source_5_present, source_fact_0_values, source_fact_7_exists, source_fact_18_required, source_fact_18_parties, source_fact_22_present, source_fact_22_project, source_fact_22_owner, source_fact_22_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_22 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (true) and not source_5_present then
  raise exception 'the named parent of going_request_sources is missing' using errcode = 'foreign_key_violation';
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) copied where project is not null and project <> '' order by project);
  if not ((not source_fact_8_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_12_exists) and ((source_fact_13_exists or source_fact_14_exists or source_fact_15_exists or source_fact_16_exists or source_fact_17_exists))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_7_exists and not source_fact_8_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_12_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_8_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_12_exists) and ((source_fact_13_exists or source_fact_14_exists or source_fact_15_exists or source_fact_16_exists or source_fact_17_exists)))) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_22_project)::text as project, (source_fact_22_owner)::text as owner, (source_fact_22_parties)::text[] as parties where source_fact_22_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_7_exists and not source_fact_8_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_12_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_8_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_12_exists) and ((source_fact_13_exists or source_fact_14_exists or source_fact_15_exists or source_fact_16_exists or source_fact_17_exists)))) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_22_project)::text as project, (source_fact_22_owner)::text as owner, (source_fact_22_parties)::text[] as parties where source_fact_22_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_7_exists and not source_fact_8_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_12_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_8_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_12_exists) and ((source_fact_13_exists or source_fact_14_exists or source_fact_15_exists or source_fact_16_exists or source_fact_17_exists)))) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_22_project)::text as project, (source_fact_22_owner)::text as owner, (source_fact_22_parties)::text[] as parties where source_fact_22_present) homes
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
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.going_requests%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_present boolean := false; source_fact_1_project text; source_fact_1_owner text; source_fact_1_parties text[];
source_1_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_3_required boolean := false; source_fact_3_parties text[] := '{}'::text[];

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
  select * into recorded_writer from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (null::text)::text, t.writer_origin);
end if;
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := recorded_writer.writer_project;
  new.writer_project_known := recorded_writer.writer_project_known;
  new.recipient_project := recorded_writer.recipient_project;
end if;
t := new;
if true then
if (t.project) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project) and ((nullif(current_setting('dispatch.viewer_open', true), '') is null or p.key = any((select public.dispatch_viewer_projects())::text[]))) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_1.present, false), source_home_1.project, source_home_1.owner, source_home_1.parties into source_0_present, source_fact_1_present, source_fact_1_project, source_fact_1_owner, source_fact_1_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_1 on true;
end if;
end if;
if true then
if (t.id) is not null then
  with source_rows as materialized (select p.owner, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_request_posts p where (p.request_id = t.id)) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_0_exists, source_fact_2_values, source_fact_3_required, source_fact_3_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (true) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_2_values) as project) copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (true) then
  if exists (select from (select source_fact_3_parties as parties where source_fact_3_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_3_parties as parties where source_fact_3_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_3_parties as parties where source_fact_3_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties, (case when source_fact_1_project is null and source_fact_1_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_1_project is null and source_fact_1_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_1_present union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 2 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_2_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_3_parties as parties where source_fact_3_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_3_parties as parties where source_fact_3_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_3_parties as parties where source_fact_3_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties, (case when source_fact_1_project is null and source_fact_1_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_1_project is null and source_fact_1_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_1_present union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 2 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties, (case when source_fact_1_project is null and source_fact_1_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_1_project is null and source_fact_1_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_1_present and (t.writer_decides is distinct from true) union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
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
return new;
end
$$;
revoke all on function public.going_requests_row_security_stamp() from public;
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
source_fact_35_present boolean := false; source_fact_35_project text; source_fact_35_owner text; source_fact_35_parties text[];
source_1_present boolean := false;
source_fact_17_exists boolean := false;
source_fact_37_present boolean := false; source_fact_37_project text; source_fact_37_owner text; source_fact_37_parties text[];
source_2_present boolean := false;
source_fact_18_exists boolean := false;
source_fact_38_present boolean := false; source_fact_38_project text; source_fact_38_owner text; source_fact_38_parties text[];
source_3_present boolean := false;
source_fact_19_exists boolean := false;
source_fact_39_present boolean := false; source_fact_39_project text; source_fact_39_owner text; source_fact_39_parties text[];
source_4_present boolean := false;
source_fact_3_exists boolean := false;
source_fact_23_present boolean := false; source_fact_23_project text; source_fact_23_owner text; source_fact_23_parties text[];
source_5_present boolean := false;
source_fact_16_exists boolean := false;
source_fact_36_present boolean := false; source_fact_36_project text; source_fact_36_owner text; source_fact_36_parties text[];
source_6_present boolean := false;
source_fact_4_exists boolean := false;
source_fact_24_present boolean := false; source_fact_24_project text; source_fact_24_owner text; source_fact_24_parties text[];
source_7_present boolean := false;
source_fact_5_exists boolean := false;
source_fact_25_present boolean := false; source_fact_25_project text; source_fact_25_owner text; source_fact_25_parties text[];
source_8_present boolean := false;
source_fact_8_exists boolean := false;
source_fact_28_present boolean := false; source_fact_28_project text; source_fact_28_owner text; source_fact_28_parties text[];
source_9_present boolean := false;
source_fact_9_exists boolean := false;
source_fact_29_present boolean := false; source_fact_29_project text; source_fact_29_owner text; source_fact_29_parties text[];
source_10_present boolean := false;
source_fact_6_exists boolean := false;
source_fact_26_present boolean := false; source_fact_26_project text; source_fact_26_owner text; source_fact_26_parties text[];
source_11_present boolean := false;
source_fact_7_exists boolean := false;
source_fact_27_present boolean := false; source_fact_27_project text; source_fact_27_owner text; source_fact_27_parties text[];
source_12_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_22_required boolean := false; source_fact_22_parties text[] := '{}'::text[];
source_fact_32_present boolean := false; source_fact_32_project text; source_fact_32_owner text; source_fact_32_parties text[];
source_13_present boolean := false;
source_fact_13_exists boolean := false;
source_fact_33_present boolean := false; source_fact_33_project text; source_fact_33_owner text; source_fact_33_parties text[];
source_14_present boolean := false;
source_fact_14_exists boolean := false;
source_fact_34_present boolean := false; source_fact_34_project text; source_fact_34_owner text; source_fact_34_parties text[];
source_15_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_20_required boolean := false; source_fact_20_parties text[] := '{}'::text[];
source_fact_30_present boolean := false; source_fact_30_project text; source_fact_30_owner text; source_fact_30_parties text[];
source_16_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_21_required boolean := false; source_fact_21_parties text[] := '{}'::text[];
source_fact_31_present boolean := false; source_fact_31_project text; source_fact_31_owner text; source_fact_31_parties text[];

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
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.id) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_35.present, false), source_home_35.project, source_home_35.owner, source_home_35.parties into source_0_present, source_fact_15_exists, source_fact_35_present, source_fact_35_project, source_fact_35_owner, source_fact_35_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_35 on true;
end if;
end if;
if true then
if (t.project_key) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project_key) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_37.present, false), source_home_37.project, source_home_37.owner, source_home_37.parties into source_1_present, source_fact_17_exists, source_fact_37_present, source_fact_37_project, source_fact_37_owner, source_fact_37_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_37 on true;
end if;
end if;
if true then
if (t.kind = 'role') then
  with source_rows as materialized (select p.key from public.projects p where (p.key = upper(substring(t.id from '^legion-([a-z][a-z0-9]{1,9})-.'))) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_38.present, false), source_home_38.project, source_home_38.owner, source_home_38.parties into source_2_present, source_fact_18_exists, source_fact_38_present, source_fact_38_project, source_fact_38_owner, source_fact_38_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_38 on true;
end if;
end if;
if true then
if (t.kind = 'artifact') then
  with source_rows as materialized (select p.key from public.projects p where (p.key = substring(t.id from '^([A-Z][A-Z0-9]{1,9})(?:-[0-9]+)?/')) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_39.present, false), source_home_39.project, source_home_39.owner, source_home_39.parties into source_3_present, source_fact_19_exists, source_fact_39_present, source_fact_39_project, source_fact_39_owner, source_fact_39_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_39 on true;
end if;
end if;
if true then
if (t.kind = 'issue') and (t.id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.id) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_23.present, false), source_home_23.project, source_home_23.owner, source_home_23.parties into source_4_present, source_fact_3_exists, source_fact_23_present, source_fact_23_project, source_fact_23_owner, source_fact_23_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_23 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'session') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.agent_sessions p where (p.id = t.id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), coalesce(source_home_36.present, false), source_home_36.project, source_home_36.owner, source_home_36.parties into source_5_present, source_fact_16_exists, source_fact_36_present, source_fact_36_project, source_fact_36_owner, source_fact_36_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_36 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.id or p.id::text = t.id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.id or p.id::text = t.id)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_24.present, false), source_home_24.project, source_home_24.owner, source_home_24.parties into source_6_present, source_fact_4_exists, source_fact_24_present, source_fact_24_project, source_fact_24_owner, source_fact_24_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_24 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_25.present, false), source_home_25.project, source_home_25.owner, source_home_25.parties into source_7_present, source_fact_5_exists, source_fact_25_present, source_fact_25_project, source_fact_25_owner, source_fact_25_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_25 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'ask') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.asks p where (p.id::text = t.id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_28.present, false), source_home_28.project, source_home_28.owner, source_home_28.parties into source_8_present, source_fact_8_exists, source_fact_28_present, source_fact_28_project, source_fact_28_owner, source_fact_28_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_28 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_29.present, false), source_home_29.project, source_home_29.owner, source_home_29.parties into source_9_present, source_fact_9_exists, source_fact_29_present, source_fact_29_project, source_fact_29_owner, source_fact_29_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_29 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'comment') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.comments p where (p.id::text = t.id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_26.present, false), source_home_26.project, source_home_26.owner, source_home_26.parties into source_10_present, source_fact_6_exists, source_fact_26_present, source_fact_26_project, source_fact_26_owner, source_fact_26_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_26 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_27.present, false), source_home_27.project, source_home_27.owner, source_home_27.parties into source_11_present, source_fact_7_exists, source_fact_27_present, source_fact_27_project, source_fact_27_owner, source_fact_27_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_27 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'result') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.check_results p where (p.id::text = t.id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_32.present, false), source_home_32.project, source_home_32.owner, source_home_32.parties into source_12_present, source_fact_2_values, source_fact_12_exists, source_fact_22_required, source_fact_22_parties, source_fact_32_present, source_fact_32_project, source_fact_32_owner, source_fact_32_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_32 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_33.present, false), source_home_33.project, source_home_33.owner, source_home_33.parties into source_13_present, source_fact_13_exists, source_fact_33_present, source_fact_33_project, source_fact_33_owner, source_fact_33_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_33 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'handoff') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.handoffs p where (p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_34.present, false), source_home_34.project, source_home_34.owner, source_home_34.parties into source_14_present, source_fact_14_exists, source_fact_34_present, source_fact_34_project, source_fact_34_owner, source_fact_34_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_34 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'message') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.messages p where (p.id::text = t.id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_30.present, false), source_home_30.project, source_home_30.owner, source_home_30.parties into source_15_present, source_fact_0_values, source_fact_10_exists, source_fact_20_required, source_fact_20_parties, source_fact_30_present, source_fact_30_project, source_fact_30_owner, source_fact_30_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_30 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_31.present, false), source_home_31.project, source_home_31.owner, source_home_31.parties into source_16_present, source_fact_1_values, source_fact_11_exists, source_fact_21_required, source_fact_21_parties, source_fact_31_present, source_fact_31_project, source_fact_31_owner, source_fact_31_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_31 on true;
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
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_subject_parties, case when not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select source_fact_22_parties as parties where source_fact_22_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select source_fact_22_parties as parties where source_fact_22_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select source_fact_22_parties as parties where source_fact_22_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_23_project)::text as project, (source_fact_23_owner)::text as owner, (source_fact_23_parties)::text[] as parties where source_fact_23_present union all select 1 as place, (source_fact_24_project)::text as project, (source_fact_24_owner)::text as owner, (source_fact_24_parties)::text[] as parties where source_fact_24_present union all select 2 as place, (source_fact_25_project)::text as project, (source_fact_25_owner)::text as owner, (source_fact_25_parties)::text[] as parties where source_fact_25_present union all select 3 as place, (source_fact_26_project)::text as project, (source_fact_26_owner)::text as owner, (source_fact_26_parties)::text[] as parties where source_fact_26_present union all select 4 as place, (source_fact_27_project)::text as project, (source_fact_27_owner)::text as owner, (source_fact_27_parties)::text[] as parties where source_fact_27_present union all select 5 as place, (source_fact_28_project)::text as project, (source_fact_28_owner)::text as owner, (source_fact_28_parties)::text[] as parties where source_fact_28_present union all select 6 as place, (source_fact_29_project)::text as project, (source_fact_29_owner)::text as owner, (source_fact_29_parties)::text[] as parties where source_fact_29_present union all select 7 as place, (source_fact_30_project)::text as project, (source_fact_30_owner)::text as owner, (source_fact_30_parties)::text[] as parties where source_fact_30_present union all select 8 as place, (source_fact_31_project)::text as project, (source_fact_31_owner)::text as owner, (source_fact_31_parties)::text[] as parties where source_fact_31_present union all select 9 as place, (source_fact_32_project)::text as project, (source_fact_32_owner)::text as owner, (source_fact_32_parties)::text[] as parties where source_fact_32_present union all select 10 as place, (source_fact_33_project)::text as project, (source_fact_33_owner)::text as owner, (source_fact_33_parties)::text[] as parties where source_fact_33_present union all select 11 as place, (source_fact_34_project)::text as project, (source_fact_34_owner)::text as owner, (source_fact_34_parties)::text[] as parties where source_fact_34_present union all select 12 as place, (source_fact_35_project)::text as project, (source_fact_35_owner)::text as owner, (source_fact_35_parties)::text[] as parties where source_fact_35_present union all select 13 as place, (source_fact_36_project)::text as project, (source_fact_36_owner)::text as owner, (source_fact_36_parties)::text[] as parties where source_fact_36_present union all select 14 as place, (source_fact_37_project)::text as project, (source_fact_37_owner)::text as owner, (source_fact_37_parties)::text[] as parties where source_fact_37_present union all select 15 as place, (source_fact_38_project)::text as project, (source_fact_38_owner)::text as owner, (source_fact_38_parties)::text[] as parties where source_fact_38_present union all select 16 as place, (source_fact_39_project)::text as project, (source_fact_39_owner)::text as owner, (source_fact_39_parties)::text[] as parties where source_fact_39_present union all select 17 as place, (null::text)::text as project, (case when t.kind = 'session' then 'session:' || t.id when t.kind = 'person' then 'person:' || t.id when t.kind in ('attribute', 'supertag', 'lens_kind', 'role', 'page') then 'deployment' else case t.made_by ->> 'kind' when 'session' then 'session:' || (t.made_by ->> 'id') when 'user' then 'person:' || (t.made_by ->> 'id') else 'deployment' end end)::text as owner, (array(select distinct person from unnest(array[(case when t.kind = 'session' then 'session:' || t.id when t.kind = 'person' then 'person:' || t.id when t.kind in ('attribute', 'supertag', 'lens_kind', 'role', 'page') then 'deployment' else case t.made_by ->> 'kind' when 'session' then 'session:' || (t.made_by ->> 'id') when 'user' then 'person:' || (t.made_by ->> 'id') else 'deployment' end end)::text]) person where person like 'person:%'))::text[] as parties ) homes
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
create or replace function public.item_person_mentions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.item_person_mentions%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_6_present boolean := false; source_fact_6_project text; source_fact_6_owner text; source_fact_6_parties text[];
source_1_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_5_present boolean := false; source_fact_5_project text; source_fact_5_owner text; source_fact_5_parties text[];
source_2_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];
source_fact_7_present boolean := false; source_fact_7_project text; source_fact_7_owner text; source_fact_7_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id)) then
if (t.ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id) then
    perform 1 from public.asks p where (p.id = t.ask_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.ask_id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_6.present, false), source_home_6.project, source_home_6.owner, source_home_6.parties into source_0_present, source_fact_2_exists, source_fact_6_present, source_fact_6_project, source_fact_6_owner, source_fact_6_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_6 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id)) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.comment_id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_5.present, false), source_home_5.project, source_home_5.owner, source_home_5.parties into source_1_present, source_fact_1_exists, source_fact_5_present, source_fact_5_project, source_fact_5_owner, source_fact_5_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_5 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id)) then
if (t.message_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) then
    perform 1 from public.messages p where (p.id = t.message_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.message_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_7.present, false), source_home_7.project, source_home_7.owner, source_home_7.parties into source_2_present, source_fact_0_values, source_fact_3_exists, source_fact_4_required, source_fact_4_parties, source_fact_7_present, source_fact_7_project, source_fact_7_owner, source_fact_7_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_7 on true;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present union all select 1 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present union all select 2 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present) homes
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
revoke all on function public.item_person_mentions_row_security_stamp() from public;
create or replace function public.kept_delivery_expiries_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.kept_delivery_expiries%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_4_present boolean := false; source_fact_4_project text; source_fact_4_owner text; source_fact_4_parties text[];
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_fact_3_required boolean := false; source_fact_3_parties text[] := '{}'::text[];
source_fact_5_present boolean := false; source_fact_5_project text; source_fact_5_owner text; source_fact_5_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind)) then
if (t.post_kind = 'comment') and (t.post_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) then
    perform 1 from public.comments p where (p.id = t.post_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.post_id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_4.present, false), source_home_4.project, source_home_4.owner, source_home_4.parties into source_0_present, source_fact_1_exists, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_4 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind)) then
if (t.post_kind in ('message', 'broadcast')) and (t.post_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) then
    perform 1 from public.messages p where (p.id = t.post_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.post_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_5.present, false), source_home_5.project, source_home_5.owner, source_home_5.parties into source_1_present, source_fact_0_values, source_fact_2_exists, source_fact_3_required, source_fact_3_parties, source_fact_5_present, source_fact_5_project, source_fact_5_owner, source_fact_5_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_5 on true;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists and not source_fact_2_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 1 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present) homes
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
revoke all on function public.kept_delivery_expiries_row_security_stamp() from public;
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
source_fact_32_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_2_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_33_exists boolean := false;
source_fact_40_exists boolean := false;
source_fact_41_required boolean := false; source_fact_41_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_6_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_7_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_8_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_9_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_17_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_45_required boolean := false; source_fact_45_parties text[] := '{}'::text[];
source_10_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_30_exists boolean := false;
source_11_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_31_exists boolean := false;
source_12_present boolean := false;
source_fact_19_values text[] := '{}'::text[];
source_fact_35_exists boolean := false;
source_fact_47_required boolean := false; source_fact_47_parties text[] := '{}'::text[];
source_fact_48_present boolean := false; source_fact_48_project text; source_fact_48_owner text; source_fact_48_parties text[];
source_13_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_15_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_fact_38_required boolean := false; source_fact_38_parties text[] := '{}'::text[];
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_16_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_fact_44_required boolean := false; source_fact_44_parties text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_18_values text[] := '{}'::text[];
source_fact_34_exists boolean := false;
source_fact_42_required boolean := false; source_fact_42_parties text[] := '{}'::text[];
source_fact_46_required boolean := false; source_fact_46_parties text[] := '{}'::text[];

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
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_12_values, source_fact_32_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') and (t.to_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_20_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_13_values, source_fact_33_exists, source_fact_40_exists, source_fact_41_required, source_fact_41_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_values, source_fact_21_exists, source_fact_36_required, source_fact_36_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_2_values, source_fact_22_exists, source_fact_37_required, source_fact_37_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_5_present, source_fact_5_values, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_6_present, source_fact_6_values, source_fact_26_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_7_present, source_fact_3_values, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_8_present, source_fact_4_values, source_fact_24_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_9_present, source_fact_9_values, source_fact_17_values, source_fact_29_exists, source_fact_45_required, source_fact_45_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_10_present, source_fact_10_values, source_fact_30_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_11_values, source_fact_31_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id)) then
if (t.message_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) then
    perform 1 from public.messages p where (p.id = t.message_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.message_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_48.present, false), source_home_48.project, source_home_48.owner, source_home_48.parties into source_12_present, source_fact_19_values, source_fact_35_exists, source_fact_47_required, source_fact_47_parties, source_fact_48_present, source_fact_48_project, source_fact_48_owner, source_fact_48_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_48 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_7_values, source_fact_15_values, source_fact_27_exists, source_fact_38_required, source_fact_38_parties, source_fact_43_required, source_fact_43_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_14_present, source_fact_8_values, source_fact_16_values, source_fact_28_exists, source_fact_39_required, source_fact_39_parties, source_fact_44_required, source_fact_44_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_15_present, source_fact_14_values, source_fact_18_values, source_fact_34_exists, source_fact_42_required, source_fact_42_parties, source_fact_46_required, source_fact_46_parties;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_40_exists union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_40_exists union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_40_exists union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_48_project)::text as project, (source_fact_48_owner)::text as owner, (source_fact_48_parties)::text[] as parties where source_fact_48_present) homes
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
revoke all on function public.message_block_refs_row_security_stamp() from public;
create or replace function public.message_block_state_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.message_block_state%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_present boolean := false; source_fact_3_project text; source_fact_3_owner text; source_fact_3_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id)) then
if (t.message_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) then
    perform 1 from public.messages p where (p.id = t.message_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.message_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present) homes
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
revoke all on function public.message_block_state_row_security_stamp() from public;
create or replace function public.message_blocks_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.message_blocks%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_present boolean := false; source_fact_3_project text; source_fact_3_owner text; source_fact_3_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id)) then
if (t.message_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) then
    perform 1 from public.messages p where (p.id = t.message_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.message_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present) homes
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
revoke all on function public.message_blocks_row_security_stamp() from public;
create or replace function public.message_deliveries_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.message_deliveries%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_1_present boolean := false; source_fact_1_project text; source_fact_1_owner text; source_fact_1_parties text[];
source_fact_2_values text[] := '{}'::text[];
source_fact_3_required boolean := false; source_fact_3_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.message_id is distinct from old.message_id); copy_replacing := (new.message_id is distinct from old.message_id); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.message_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.messages p where (p.id = t.message_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.message_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), coalesce(source_home_1.present, false), source_home_1.project, source_home_1.owner, source_home_1.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_exists, source_fact_1_present, source_fact_1_project, source_fact_1_owner, source_fact_1_parties, source_fact_2_values, source_fact_3_required, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_1 on true;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_2_values) as project) copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not source_fact_0_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select source_fact_3_parties as parties where source_fact_3_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_3_parties as parties where source_fact_3_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_3_parties as parties where source_fact_3_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if new.error is not null then
  if tg_op = 'INSERT' or new.error is distinct from old.error or new.error_author is distinct from old.error_author then
    new.copied_project_keys := coalesce((select array_agg(distinct project order by project) from unnest(new.copied_project_keys || array[coalesce((select p.key from public.projects p where p.key = coalesce(public.dispatch_viewer_project(), new.error_author->>'project')), (select held.project_key from public.agent_sessions held where new.error_author->>'kind' = 'session' and held.id = new.error_author->>'id' and held.placed_by_broker), '')]) project where project is distinct from ''), '{}');
    t := new;
  end if;
end if;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_0_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties where source_fact_1_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_0_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_2_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_3_parties as parties where source_fact_3_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_3_parties as parties where source_fact_3_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_3_parties as parties where source_fact_3_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties where source_fact_1_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_0_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties ) homes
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
revoke all on function public.message_deliveries_row_security_stamp() from public;
create or replace function public.message_send_request_keys_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.message_send_request_keys%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_present boolean := false; source_fact_3_project text; source_fact_3_owner text; source_fact_3_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.message_id is distinct from old.message_id); copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id)) then
if (t.message_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) then
    perform 1 from public.messages p where (p.id = t.message_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.message_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.message_id is not null) and not source_0_present then
  raise exception 'the named parent of message_send_request_keys is missing' using errcode = 'foreign_key_violation';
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present) homes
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
revoke all on function public.message_send_request_keys_row_security_stamp() from public;
create or replace function public.messages_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.messages%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_2_present boolean := false; source_fact_2_project text; source_fact_2_owner text; source_fact_2_parties text[];
source_1_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_5_values text[] := '{}'::text[];
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_9_required boolean := false; source_fact_9_parties text[] := '{}'::text[];
source_2_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_7_values text[] := '{}'::text[];
source_fact_10_required boolean := false; source_fact_10_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.author is distinct from old.author or new.body is distinct from old.body or new.issue_key is distinct from old.issue_key or new.target is distinct from old.target or new.in_reply_to is distinct from old.in_reply_to or new.replies_to_quote is distinct from old.replies_to_quote or new.replies_to_block is distinct from old.replies_to_block or new.writer_origin is distinct from old.writer_origin or new.writer_person is distinct from old.writer_person or new.writer_project is distinct from old.writer_project or new.writer_recorded is distinct from old.writer_recorded); copy_replacing := (new.in_reply_to is distinct from old.in_reply_to or new.replies_to_quote is distinct from old.replies_to_quote or new.replies_to_block is distinct from old.replies_to_block or new.undelivered_role is distinct from old.undelivered_role or new.undelivered_event_ids is distinct from old.undelivered_event_ids); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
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
if tg_op = 'INSERT' or (new.target is distinct from old.target) then
  select named.recipient_project, named.recipient_person, named.recipient_sight into new.recipient_project, new.recipient_person, new.recipient_decided from public.dispatch_recipient_keys((t.target)::text, true) named;
elsif old.recipient_decided is not null then
  new.recipient_project := old.recipient_project;
  new.recipient_person := old.recipient_person;
  new.recipient_decided := old.recipient_decided;
else
  select named.recipient_project, named.recipient_person, named.recipient_sight into new.recipient_project, new.recipient_person, new.recipient_decided from public.dispatch_recipient_keys((t.target)::text, false) named;
end if;
t := new;
if tg_op = 'INSERT' or replacing or was_unfilled or new.writer_project_known is null then
  select * into recorded_writer from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (t.target)::text, t.recipient_decided is not null, t.recipient_project, t.recipient_person, t.writer_origin);
end if;
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := recorded_writer.writer_project;
  new.writer_project_known := recorded_writer.writer_project_known;
end if;
t := new;
if (new.undelivered_role is null) <> (new.undelivered_event_ids is null) then
  raise exception 'undelivered message sources require both role and event ids' using errcode = 'foreign_key_violation';
end if;
if new.undelivered_role is not null and (tg_op = 'INSERT' or copy_replacing) then
  if btrim(new.undelivered_role) = '' or new.issue_key is null or cardinality(new.undelivered_event_ids) = 0
    or new.undelivered_event_ids is distinct from array(select distinct event_id from unnest(new.undelivered_event_ids) event_id where event_id > 0 order by event_id) then
    raise exception 'undelivered message sources require canonical event ids and an issue' using errcode = 'foreign_key_violation';
  end if;
  perform 1 from public.outbox_role_undelivered_notes p where p.role = new.undelivered_role and p.event_id = any(new.undelivered_event_ids) for key share;
  if exists (select from unnest(new.undelivered_event_ids) named(event_id) where not exists (
    select from public.outbox_role_undelivered_notes p join public.events original on original.id = p.event_id
    where p.event_id = named.event_id and p.role = new.undelivered_role
      and p.issue_key = new.issue_key and (p.message_id is null or p.message_id = new.id))) then
    raise exception 'an undelivered message source is missing or belongs to another issue or message' using errcode = 'foreign_key_violation';
  end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_2.present, false), source_home_2.project, source_home_2.owner, source_home_2.parties into source_0_present, source_fact_2_present, source_fact_2_project, source_fact_2_owner, source_fact_2_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_2 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.issue_key is not null) and not source_0_present then
  raise exception 'the named parent of messages is missing' using errcode = 'foreign_key_violation';
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.in_reply_to is distinct from old.in_reply_to or new.replies_to_block is distinct from old.replies_to_block or new.replies_to_quote is distinct from old.replies_to_quote) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if ((t.replies_to_quote is not null or t.replies_to_block is not null)) and (t.in_reply_to) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.in_reply_to is distinct from old.in_reply_to or new.replies_to_block is distinct from old.replies_to_block or new.replies_to_quote is distinct from old.replies_to_quote) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.messages p where (p.id = t.in_reply_to) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.in_reply_to) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_0_exists, source_fact_4_values, source_fact_5_values, source_fact_8_required, source_fact_8_parties, source_fact_9_required, source_fact_9_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.in_reply_to is distinct from old.in_reply_to)) then
if (t.in_reply_to) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.in_reply_to is distinct from old.in_reply_to) then
    perform 1 from public.messages p where (p.id = t.in_reply_to) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.parties, p.project_key from public.messages p where (p.id = t.in_reply_to) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.parties))::text from source_rows p where p.project_key is null) into source_2_present, source_fact_3_values;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.undelivered_event_ids is distinct from old.undelivered_event_ids or new.undelivered_role is distinct from old.undelivered_role) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.undelivered_role) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.undelivered_event_ids is distinct from old.undelivered_event_ids or new.undelivered_role is distinct from old.undelivered_role) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.outbox_role_undelivered_notes p where (p.role = t.undelivered_role) and (p.event_id = any(t.undelivered_event_ids)) order by p.event_id, p.role for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.outbox_role_undelivered_notes p where (p.role = t.undelivered_role) and (p.event_id = any(t.undelivered_event_ids)) order by p.event_id, p.role) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_exists, source_fact_6_values, source_fact_7_values, source_fact_10_required, source_fact_10_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) copied where project is not null and project <> '' order by project);
  if not ((coalesce(t.author ->> 'kind', '') <> 'system' or coalesce(t.author ->> 'id', '') <> 'dispatch-outbox' or (t.undelivered_role is not null and t.undelivered_event_ids is not null)) and (not source_fact_0_exists and not source_fact_0_exists and not source_fact_1_exists and not source_fact_1_exists)) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then array(select distinct person from (select unnest(home.parties) as person union all select unnest(source_fact_3_values) as person) thread where person like 'person:%' order by person) end as key_parties, case when not (coalesce(t.author ->> 'kind', '') <> 'system' or coalesce(t.author ->> 'id', '') <> 'dispatch-outbox' or (t.undelivered_role is not null and t.undelivered_event_ids is not null)) or (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((coalesce(t.author ->> 'kind', '') <> 'system' or coalesce(t.author ->> 'id', '') <> 'dispatch-outbox' or (t.undelivered_role is not null and t.undelivered_event_ids is not null)) and (not source_fact_0_exists and not source_fact_0_exists and not source_fact_1_exists and not source_fact_1_exists)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties, (case when source_fact_2_project is null and source_fact_2_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_2_project is null and source_fact_2_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_2_present union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 2 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then array(select distinct person from (select unnest(home.parties) as person union all select unnest(source_fact_3_values) as person) thread where person like 'person:%' order by person) end as key_parties, case when not (coalesce(t.author ->> 'kind', '') <> 'system' or coalesce(t.author ->> 'id', '') <> 'dispatch-outbox' or (t.undelivered_role is not null and t.undelivered_event_ids is not null)) or (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((coalesce(t.author ->> 'kind', '') <> 'system' or coalesce(t.author ->> 'id', '') <> 'dispatch-outbox' or (t.undelivered_role is not null and t.undelivered_event_ids is not null)) and (not source_fact_0_exists and not source_fact_0_exists and not source_fact_1_exists and not source_fact_1_exists)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties, (case when source_fact_2_project is null and source_fact_2_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_2_project is null and source_fact_2_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_2_present union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 2 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then array(select distinct person from (select unnest(home.parties) as person union all select unnest(source_fact_3_values) as person) thread where person like 'person:%' order by person) end as key_parties, case when not (coalesce(t.author ->> 'kind', '') <> 'system' or coalesce(t.author ->> 'id', '') <> 'dispatch-outbox' or (t.undelivered_role is not null and t.undelivered_event_ids is not null)) or (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((coalesce(t.author ->> 'kind', '') <> 'system' or coalesce(t.author ->> 'id', '') <> 'dispatch-outbox' or (t.undelivered_role is not null and t.undelivered_event_ids is not null)) and (not source_fact_0_exists and not source_fact_0_exists and not source_fact_1_exists and not source_fact_1_exists)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties, (case when source_fact_2_project is null and source_fact_2_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_2_project is null and source_fact_2_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_2_present union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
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
return new;
end
$$;
revoke all on function public.messages_row_security_stamp() from public;
create or replace function public.outbox_role_copy_expiries_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.outbox_role_copy_expiries%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_present boolean := false; source_fact_3_project text; source_fact_3_owner text; source_fact_3_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.event_id is distinct from old.event_id)) then
if (t.event_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.event_id is distinct from old.event_id) then
    perform 1 from public.events p where (p.id = t.event_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.events p where (p.id = t.event_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present) homes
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
revoke all on function public.outbox_role_copy_expiries_row_security_stamp() from public;
create or replace function public.outbox_role_undelivered_notes_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.outbox_role_undelivered_notes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_2_present boolean := false; source_fact_2_project text; source_fact_2_owner text; source_fact_2_parties text[];
source_1_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_2_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_4_values text[] := '{}'::text[];
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := (new.event_id is distinct from old.event_id or new.artifact_id is distinct from old.artifact_id); was_unfilled := (old.project_key is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if tg_op = 'INSERT' or copy_replacing then
  perform 1 from public.events p where p.id = new.event_id for key share;
end if;
if (tg_op = 'INSERT' or copy_replacing) and not exists (select from public.events p where p.id = new.event_id and
  (p.issue_key = new.issue_key or (p.issue_key is null and exists (select from public.artifacts a where a.id = p.artifact_id and a.issue_key = new.issue_key)))) then
  raise exception 'the undelivered note source is missing or belongs to another issue' using errcode = 'foreign_key_violation';
end if;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_2.present, false), source_home_2.project, source_home_2.owner, source_home_2.parties into source_0_present, source_fact_2_present, source_fact_2_project, source_fact_2_owner, source_fact_2_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_2 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing) and (t.issue_key is not null) and not source_0_present then
  raise exception 'the named parent of outbox_role_undelivered_notes is missing' using errcode = 'foreign_key_violation';
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), array(select (p.subject_project)::text from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_1_exists, source_fact_5_values, source_fact_8_required, source_fact_8_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing) and (t.artifact_id is not null) and not source_1_present then
  raise exception 'the named parent of outbox_role_undelivered_notes is missing' using errcode = 'foreign_key_violation';
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.event_id is distinct from old.event_id) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.event_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.event_id is distinct from old.event_id) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.events p where (p.id = t.event_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.events p where (p.id = t.event_id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), array(select (p.subject_project)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_0_exists, source_fact_3_values, source_fact_4_values, source_fact_6_required, source_fact_6_parties, source_fact_7_required, source_fact_7_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing) and (true) and not source_2_present then
  raise exception 'the named parent of outbox_role_undelivered_notes is missing' using errcode = 'foreign_key_violation';
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project) copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not source_fact_0_exists and not source_fact_1_exists and not source_fact_1_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_0_exists and not source_fact_1_exists and not source_fact_1_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties where source_fact_2_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_0_exists and not source_fact_1_exists and not source_fact_1_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties where source_fact_2_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
select * into k from (select home.project as key_project_key, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_0_exists and not source_fact_1_exists and not source_fact_1_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties where source_fact_2_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.outbox_role_undelivered_notes_row_security_stamp() from public;
create or replace function public.post_body_history_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.post_body_history%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_2_present boolean := false; source_fact_2_project text; source_fact_2_owner text; source_fact_2_parties text[];
source_1_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_3_present boolean := false; source_fact_3_project text; source_fact_3_owner text; source_fact_3_parties text[];
source_fact_4_values text[] := '{}'::text[];
source_fact_5_required boolean := false; source_fact_5_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.comment_id is distinct from old.comment_id or new.message_id is distinct from old.message_id or new.body is distinct from old.body); copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.comment_id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_2.present, false), source_home_2.project, source_home_2.owner, source_home_2.parties into source_0_present, source_fact_0_exists, source_fact_2_present, source_fact_2_project, source_fact_2_owner, source_fact_2_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_2 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.message_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.messages p where (p.id = t.message_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.message_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_1_exists, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties, source_fact_4_values, source_fact_5_required, source_fact_5_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_4_values) as project) copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_0_exists and not source_fact_1_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select source_fact_5_parties as parties where source_fact_5_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_5_parties as parties where source_fact_5_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_5_parties as parties where source_fact_5_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_0_exists and not source_fact_1_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties where source_fact_2_present union all select 1 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_0_exists and not source_fact_1_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_4_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_5_parties as parties where source_fact_5_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_5_parties as parties where source_fact_5_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_5_parties as parties where source_fact_5_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties where source_fact_2_present union all select 1 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_0_exists and not source_fact_1_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties ) homes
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
revoke all on function public.post_body_history_row_security_stamp() from public;
create or replace function public.request_keys_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.request_keys%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_9_exists boolean := false;
source_fact_30_present boolean := false; source_fact_30_project text; source_fact_30_owner text; source_fact_30_parties text[];
source_1_present boolean := false;
source_fact_21_exists boolean := false;
source_fact_42_present boolean := false; source_fact_42_project text; source_fact_42_owner text; source_fact_42_parties text[];
source_2_present boolean := false;
source_fact_8_exists boolean := false;
source_fact_29_present boolean := false; source_fact_29_project text; source_fact_29_owner text; source_fact_29_parties text[];
source_3_present boolean := false;
source_fact_19_exists boolean := false;
source_fact_40_present boolean := false; source_fact_40_project text; source_fact_40_owner text; source_fact_40_parties text[];
source_4_present boolean := false;
source_fact_5_exists boolean := false;
source_fact_26_present boolean := false; source_fact_26_project text; source_fact_26_owner text; source_fact_26_parties text[];
source_5_present boolean := false;
source_fact_6_exists boolean := false;
source_fact_27_present boolean := false; source_fact_27_project text; source_fact_27_owner text; source_fact_27_parties text[];
source_6_present boolean := false;
source_fact_10_exists boolean := false;
source_fact_31_present boolean := false; source_fact_31_project text; source_fact_31_owner text; source_fact_31_parties text[];
source_7_present boolean := false;
source_fact_11_exists boolean := false;
source_fact_32_present boolean := false; source_fact_32_project text; source_fact_32_owner text; source_fact_32_parties text[];
source_8_present boolean := false;
source_fact_3_exists boolean := false;
source_fact_24_present boolean := false; source_fact_24_project text; source_fact_24_owner text; source_fact_24_parties text[];
source_9_present boolean := false;
source_fact_14_exists boolean := false;
source_fact_35_present boolean := false; source_fact_35_project text; source_fact_35_owner text; source_fact_35_parties text[];
source_10_present boolean := false;
source_fact_13_exists boolean := false;
source_fact_34_present boolean := false; source_fact_34_project text; source_fact_34_owner text; source_fact_34_parties text[];
source_fact_46_values text[] := '{}'::text[];
source_fact_53_required boolean := false; source_fact_53_parties text[] := '{}'::text[];
source_11_present boolean := false;
source_fact_18_exists boolean := false;
source_fact_39_present boolean := false; source_fact_39_project text; source_fact_39_owner text; source_fact_39_parties text[];
source_12_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_23_present boolean := false; source_fact_23_project text; source_fact_23_owner text; source_fact_23_parties text[];
source_fact_43_values text[] := '{}'::text[];
source_fact_50_required boolean := false; source_fact_50_parties text[] := '{}'::text[];
source_13_present boolean := false;
source_fact_20_exists boolean := false;
source_fact_41_present boolean := false; source_fact_41_project text; source_fact_41_owner text; source_fact_41_parties text[];
source_fact_49_values text[] := '{}'::text[];
source_fact_56_required boolean := false; source_fact_56_parties text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_7_exists boolean := false;
source_fact_28_present boolean := false; source_fact_28_project text; source_fact_28_owner text; source_fact_28_parties text[];
source_15_present boolean := false;
source_fact_15_exists boolean := false;
source_fact_36_present boolean := false; source_fact_36_project text; source_fact_36_owner text; source_fact_36_parties text[];
source_16_present boolean := false;
source_fact_16_exists boolean := false;
source_fact_37_present boolean := false; source_fact_37_project text; source_fact_37_owner text; source_fact_37_parties text[];
source_fact_47_values text[] := '{}'::text[];
source_fact_54_required boolean := false; source_fact_54_parties text[] := '{}'::text[];
source_17_present boolean := false;
source_fact_17_exists boolean := false;
source_fact_38_present boolean := false; source_fact_38_project text; source_fact_38_owner text; source_fact_38_parties text[];
source_fact_48_values text[] := '{}'::text[];
source_fact_55_required boolean := false; source_fact_55_parties text[] := '{}'::text[];
source_18_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_22_required boolean := false; source_fact_22_parties text[] := '{}'::text[];
source_19_present boolean := false;
source_fact_4_exists boolean := false;
source_fact_25_present boolean := false; source_fact_25_project text; source_fact_25_owner text; source_fact_25_parties text[];
source_fact_44_values text[] := '{}'::text[];
source_fact_51_required boolean := false; source_fact_51_parties text[] := '{}'::text[];
source_20_present boolean := false;
source_fact_12_exists boolean := false;
source_fact_33_present boolean := false; source_fact_33_project text; source_fact_33_owner text; source_fact_33_parties text[];
source_fact_45_values text[] := '{}'::text[];
source_fact_52_required boolean := false; source_fact_52_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.recovery is distinct from old.recovery or new.source_relation is distinct from old.source_relation or new.source_id is distinct from old.source_id); copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null or old.owner is not distinct from 'deployment'; end if;
t := new;
t := new;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null then
if (t.recovery -> 'answer' ->> 'project') is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.recovery -> 'answer' ->> 'project') order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_30.present, false), source_home_30.project, source_home_30.owner, source_home_30.parties into source_0_present, source_fact_9_exists, source_fact_30_present, source_fact_30_project, source_fact_30_owner, source_fact_30_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_30 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null then
if (t.source_relation = 'projects') and (t.source_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.source_id) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_42.present, false), source_home_42.project, source_home_42.owner, source_home_42.parties into source_1_present, source_fact_21_exists, source_fact_42_present, source_fact_42_project, source_fact_42_owner, source_fact_42_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_42 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.recovery -> 'issue' ->> 'key' or p.key = t.recovery -> 'answer' ->> 'issue') order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_29.present, false), source_home_29.project, source_home_29.owner, source_home_29.parties into source_2_present, source_fact_8_exists, source_fact_29_present, source_fact_29_project, source_fact_29_owner, source_fact_29_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_29 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null then
if (t.source_relation = 'issues') and (t.source_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.source_id) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_40.present, false), source_home_40.project, source_home_40.owner, source_home_40.parties into source_3_present, source_fact_19_exists, source_fact_40_present, source_fact_40_project, source_fact_40_owner, source_fact_40_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_40 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.recovery ->> 'artifact_id') is not null and (t.recovery ->> 'version') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.artifact_versions p where (p.artifact_id::text = t.recovery ->> 'artifact_id') and (p.artifact_id = (case when (t.recovery ->> 'artifact_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.recovery ->> 'artifact_id')::uuid end)) and (p.number::text = t.recovery ->> 'version') and (p.number = (case when (t.recovery ->> 'version') ~ '^-?[0-9]{1,18}$' then (t.recovery ->> 'version')::bigint end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.artifact_versions p where (p.artifact_id::text = t.recovery ->> 'artifact_id') and (p.artifact_id = (case when (t.recovery ->> 'artifact_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.recovery ->> 'artifact_id')::uuid end)) and (p.number::text = t.recovery ->> 'version') and (p.number = (case when (t.recovery ->> 'version') ~ '^-?[0-9]{1,18}$' then (t.recovery ->> 'version')::bigint end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), coalesce(source_home_26.present, false), source_home_26.project, source_home_26.owner, source_home_26.parties into source_4_present, source_fact_5_exists, source_fact_26_present, source_fact_26_project, source_fact_26_owner, source_fact_26_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_26 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.recovery ->> 'artifact_id') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.artifacts p where (p.id::text = t.recovery ->> 'artifact_id') order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = t.recovery ->> 'artifact_id') order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_27.present, false), source_home_27.project, source_home_27.owner, source_home_27.parties into source_5_present, source_fact_6_exists, source_fact_27_present, source_fact_27_project, source_fact_27_owner, source_fact_27_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_27 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'artifacts') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.artifacts p where (p.id::text = t.source_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = t.source_id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_31.present, false), source_home_31.project, source_home_31.owner, source_home_31.parties into source_6_present, source_fact_10_exists, source_fact_31_present, source_fact_31_project, source_fact_31_owner, source_fact_31_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_31 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'asks') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.asks p where (p.id::text = t.source_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.source_id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_32.present, false), source_home_32.project, source_home_32.owner, source_home_32.parties into source_7_present, source_fact_11_exists, source_fact_32_present, source_fact_32_project, source_fact_32_owner, source_fact_32_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_32 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.recovery ->> 'comment_id') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id::text = t.recovery ->> 'comment_id') order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.recovery ->> 'comment_id') order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_24.present, false), source_home_24.project, source_home_24.owner, source_home_24.parties into source_8_present, source_fact_3_exists, source_fact_24_present, source_fact_24_project, source_fact_24_owner, source_fact_24_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_24 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'comments') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id::text = t.source_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.source_id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_35.present, false), source_home_35.project, source_home_35.owner, source_home_35.parties into source_9_present, source_fact_14_exists, source_fact_35_present, source_fact_35_project, source_fact_35_owner, source_fact_35_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_35 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'check_results') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.check_results p where (p.id::text = t.source_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.source_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), coalesce(source_home_34.present, false), source_home_34.project, source_home_34.owner, source_home_34.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_10_present, source_fact_13_exists, source_fact_34_present, source_fact_34_project, source_fact_34_owner, source_fact_34_parties, source_fact_46_values, source_fact_53_required, source_fact_53_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_34 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'handoffs') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.handoffs p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_39.present, false), source_home_39.project, source_home_39.owner, source_home_39.parties into source_11_present, source_fact_18_exists, source_fact_39_present, source_fact_39_project, source_fact_39_owner, source_fact_39_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_39 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.recovery ->> 'message_id') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.messages p where (p.id::text = t.recovery ->> 'message_id') order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.recovery ->> 'message_id') order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), coalesce(source_home_23.present, false), source_home_23.project, source_home_23.owner, source_home_23.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_12_present, source_fact_2_exists, source_fact_23_present, source_fact_23_project, source_fact_23_owner, source_fact_23_parties, source_fact_43_values, source_fact_50_required, source_fact_50_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_23 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'messages') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.messages p where (p.id::text = t.source_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.source_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), coalesce(source_home_41.present, false), source_home_41.project, source_home_41.owner, source_home_41.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_20_exists, source_fact_41_present, source_fact_41_project, source_fact_41_owner, source_fact_41_parties, source_fact_49_values, source_fact_56_required, source_fact_56_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_41 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.recovery ->> 'definition_id') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.definitions p where (p.id::text = t.recovery ->> 'definition_id') and (p.id = (case when (t.recovery ->> 'definition_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.recovery ->> 'definition_id')::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project from public.definitions p where (p.id::text = t.recovery ->> 'definition_id') and (p.id = (case when (t.recovery ->> 'definition_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.recovery ->> 'definition_id')::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project is null and p.owner is null), coalesce(source_home_28.present, false), source_home_28.project, source_home_28.owner, source_home_28.parties into source_14_present, source_fact_7_exists, source_fact_28_present, source_fact_28_project, source_fact_28_owner, source_fact_28_parties from (values (0)) one left join lateral (select true as present, (p.project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_28 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'definitions') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.definitions p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project from public.definitions p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project is null and p.owner is null), coalesce(source_home_36.present, false), source_home_36.project, source_home_36.owner, source_home_36.parties into source_15_present, source_fact_15_exists, source_fact_36_present, source_fact_36_project, source_fact_36_owner, source_fact_36_parties from (values (0)) one left join lateral (select true as present, (p.project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_36 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'going_requests') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.going_requests p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_requests p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), coalesce(source_home_37.present, false), source_home_37.project, source_home_37.owner, source_home_37.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_16_present, source_fact_16_exists, source_fact_37_present, source_fact_37_project, source_fact_37_owner, source_fact_37_parties, source_fact_47_values, source_fact_54_required, source_fact_54_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_37 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'going_runs') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.going_runs p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_runs p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), coalesce(source_home_38.present, false), source_home_38.project, source_home_38.owner, source_home_38.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_17_present, source_fact_17_exists, source_fact_38_present, source_fact_38_project, source_fact_38_owner, source_fact_38_parties, source_fact_48_values, source_fact_55_required, source_fact_55_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_38 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.idempotency_key is distinct from old.idempotency_key or new.login is distinct from old.login)) then
if (t.login) is not null and (t.idempotency_key) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.idempotency_key is distinct from old.idempotency_key or new.login is distinct from old.login) then
    perform 1 from public.request_key_steps p where (p.login = t.login) and (p.idempotency_key = t.idempotency_key) order by p.login, p.idempotency_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.request_key_steps p where (p.login = t.login) and (p.idempotency_key = t.idempotency_key) order by p.login, p.idempotency_key, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_18_present, source_fact_0_values, source_fact_1_exists, source_fact_22_required, source_fact_22_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.recovery ->> 'broadcast_id') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.broadcasts p where (p.id::text = t.recovery ->> 'broadcast_id') and (p.id = (case when (t.recovery ->> 'broadcast_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.recovery ->> 'broadcast_id')::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.broadcasts p where (p.id::text = t.recovery ->> 'broadcast_id') and (p.id = (case when (t.recovery ->> 'broadcast_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.recovery ->> 'broadcast_id')::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), coalesce(source_home_25.present, false), source_home_25.project, source_home_25.owner, source_home_25.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_19_present, source_fact_4_exists, source_fact_25_present, source_fact_25_project, source_fact_25_owner, source_fact_25_parties, source_fact_44_values, source_fact_51_required, source_fact_51_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_25 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'broadcasts') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.broadcasts p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.broadcasts p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), coalesce(source_home_33.present, false), source_home_33.project, source_home_33.owner, source_home_33.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_20_present, source_fact_12_exists, source_fact_33_present, source_fact_33_project, source_fact_33_owner, source_fact_33_parties, source_fact_45_values, source_fact_52_required, source_fact_52_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_33 on true;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_43_values) as project union all select unnest(source_fact_44_values) as project union all select unnest(source_fact_45_values) as project union all select unnest(source_fact_46_values) as project union all select unnest(source_fact_47_values) as project union all select unnest(source_fact_48_values) as project union all select unnest(source_fact_49_values) as project) copied where project is not null and project <> '' order by project);
  if not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (replacing) then
  if exists (select from (select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select source_fact_55_parties as parties where source_fact_55_required union all select source_fact_56_parties as parties where source_fact_56_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select source_fact_55_parties as parties where source_fact_55_required union all select source_fact_56_parties as parties where source_fact_56_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select source_fact_55_parties as parties where source_fact_55_required union all select source_fact_56_parties as parties where source_fact_56_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_22_parties as parties where source_fact_22_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_22_parties as parties where source_fact_22_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_22_parties as parties where source_fact_22_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_23_project)::text as project, (source_fact_23_owner)::text as owner, (source_fact_23_parties)::text[] as parties where source_fact_23_present union all select 1 as place, (source_fact_24_project)::text as project, (source_fact_24_owner)::text as owner, (source_fact_24_parties)::text[] as parties where source_fact_24_present union all select 2 as place, (source_fact_25_project)::text as project, (source_fact_25_owner)::text as owner, (source_fact_25_parties)::text[] as parties where source_fact_25_present union all select 3 as place, (source_fact_26_project)::text as project, (source_fact_26_owner)::text as owner, (source_fact_26_parties)::text[] as parties where source_fact_26_present union all select 4 as place, (source_fact_27_project)::text as project, (source_fact_27_owner)::text as owner, (source_fact_27_parties)::text[] as parties where source_fact_27_present union all select 5 as place, (source_fact_28_project)::text as project, (source_fact_28_owner)::text as owner, (source_fact_28_parties)::text[] as parties where source_fact_28_present union all select 6 as place, (source_fact_29_project)::text as project, (source_fact_29_owner)::text as owner, (source_fact_29_parties)::text[] as parties where source_fact_29_present union all select 7 as place, (source_fact_30_project)::text as project, (source_fact_30_owner)::text as owner, (source_fact_30_parties)::text[] as parties where source_fact_30_present union all select 8 as place, (source_fact_31_project)::text as project, (source_fact_31_owner)::text as owner, (source_fact_31_parties)::text[] as parties where source_fact_31_present union all select 9 as place, (source_fact_32_project)::text as project, (source_fact_32_owner)::text as owner, (source_fact_32_parties)::text[] as parties where source_fact_32_present union all select 10 as place, (source_fact_33_project)::text as project, (source_fact_33_owner)::text as owner, (source_fact_33_parties)::text[] as parties where source_fact_33_present union all select 11 as place, (source_fact_34_project)::text as project, (source_fact_34_owner)::text as owner, (source_fact_34_parties)::text[] as parties where source_fact_34_present union all select 12 as place, (source_fact_35_project)::text as project, (source_fact_35_owner)::text as owner, (source_fact_35_parties)::text[] as parties where source_fact_35_present union all select 13 as place, (source_fact_36_project)::text as project, (source_fact_36_owner)::text as owner, (source_fact_36_parties)::text[] as parties where source_fact_36_present union all select 14 as place, (source_fact_37_project)::text as project, (source_fact_37_owner)::text as owner, (source_fact_37_parties)::text[] as parties where source_fact_37_present union all select 15 as place, (source_fact_38_project)::text as project, (source_fact_38_owner)::text as owner, (source_fact_38_parties)::text[] as parties where source_fact_38_present union all select 16 as place, (source_fact_39_project)::text as project, (source_fact_39_owner)::text as owner, (source_fact_39_parties)::text[] as parties where source_fact_39_present union all select 17 as place, (source_fact_40_project)::text as project, (source_fact_40_owner)::text as owner, (source_fact_40_parties)::text[] as parties where source_fact_40_present union all select 18 as place, (source_fact_41_project)::text as project, (source_fact_41_owner)::text as owner, (source_fact_41_parties)::text[] as parties where source_fact_41_present union all select 19 as place, (source_fact_42_project)::text as project, (source_fact_42_owner)::text as owner, (source_fact_42_parties)::text[] as parties where source_fact_42_present union all select 20 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_43_values) as project union all select unnest(source_fact_44_values) as project union all select unnest(source_fact_45_values) as project union all select unnest(source_fact_46_values) as project union all select unnest(source_fact_47_values) as project union all select unnest(source_fact_48_values) as project union all select unnest(source_fact_49_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_22_parties as parties where source_fact_22_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select source_fact_55_parties as parties where source_fact_55_required union all select source_fact_56_parties as parties where source_fact_56_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_22_parties as parties where source_fact_22_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select source_fact_55_parties as parties where source_fact_55_required union all select source_fact_56_parties as parties where source_fact_56_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_22_parties as parties where source_fact_22_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select source_fact_55_parties as parties where source_fact_55_required union all select source_fact_56_parties as parties where source_fact_56_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_23_project)::text as project, (source_fact_23_owner)::text as owner, (source_fact_23_parties)::text[] as parties where source_fact_23_present union all select 1 as place, (source_fact_24_project)::text as project, (source_fact_24_owner)::text as owner, (source_fact_24_parties)::text[] as parties where source_fact_24_present union all select 2 as place, (source_fact_25_project)::text as project, (source_fact_25_owner)::text as owner, (source_fact_25_parties)::text[] as parties where source_fact_25_present union all select 3 as place, (source_fact_26_project)::text as project, (source_fact_26_owner)::text as owner, (source_fact_26_parties)::text[] as parties where source_fact_26_present union all select 4 as place, (source_fact_27_project)::text as project, (source_fact_27_owner)::text as owner, (source_fact_27_parties)::text[] as parties where source_fact_27_present union all select 5 as place, (source_fact_28_project)::text as project, (source_fact_28_owner)::text as owner, (source_fact_28_parties)::text[] as parties where source_fact_28_present union all select 6 as place, (source_fact_29_project)::text as project, (source_fact_29_owner)::text as owner, (source_fact_29_parties)::text[] as parties where source_fact_29_present union all select 7 as place, (source_fact_30_project)::text as project, (source_fact_30_owner)::text as owner, (source_fact_30_parties)::text[] as parties where source_fact_30_present union all select 8 as place, (source_fact_31_project)::text as project, (source_fact_31_owner)::text as owner, (source_fact_31_parties)::text[] as parties where source_fact_31_present union all select 9 as place, (source_fact_32_project)::text as project, (source_fact_32_owner)::text as owner, (source_fact_32_parties)::text[] as parties where source_fact_32_present union all select 10 as place, (source_fact_33_project)::text as project, (source_fact_33_owner)::text as owner, (source_fact_33_parties)::text[] as parties where source_fact_33_present union all select 11 as place, (source_fact_34_project)::text as project, (source_fact_34_owner)::text as owner, (source_fact_34_parties)::text[] as parties where source_fact_34_present union all select 12 as place, (source_fact_35_project)::text as project, (source_fact_35_owner)::text as owner, (source_fact_35_parties)::text[] as parties where source_fact_35_present union all select 13 as place, (source_fact_36_project)::text as project, (source_fact_36_owner)::text as owner, (source_fact_36_parties)::text[] as parties where source_fact_36_present union all select 14 as place, (source_fact_37_project)::text as project, (source_fact_37_owner)::text as owner, (source_fact_37_parties)::text[] as parties where source_fact_37_present union all select 15 as place, (source_fact_38_project)::text as project, (source_fact_38_owner)::text as owner, (source_fact_38_parties)::text[] as parties where source_fact_38_present union all select 16 as place, (source_fact_39_project)::text as project, (source_fact_39_owner)::text as owner, (source_fact_39_parties)::text[] as parties where source_fact_39_present union all select 17 as place, (source_fact_40_project)::text as project, (source_fact_40_owner)::text as owner, (source_fact_40_parties)::text[] as parties where source_fact_40_present union all select 18 as place, (source_fact_41_project)::text as project, (source_fact_41_owner)::text as owner, (source_fact_41_parties)::text[] as parties where source_fact_41_present union all select 19 as place, (source_fact_42_project)::text as project, (source_fact_42_owner)::text as owner, (source_fact_42_parties)::text[] as parties where source_fact_42_present union all select 20 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.subject_project := old.subject_project;
t.owner := old.owner;
t.parties := old.parties;
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_22_parties as parties where source_fact_22_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_22_parties as parties where source_fact_22_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_22_parties as parties where source_fact_22_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 1 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 2 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 3 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 4 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 5 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 6 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 7 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 8 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 9 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 10 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 11 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 12 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 13 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 14 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 15 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 16 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 17 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 18 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 19 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 20 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.request_keys_row_security_stamp() from public;
create or replace function public.search_items_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.search_items%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_7_present boolean := false; source_fact_7_project text; source_fact_7_owner text; source_fact_7_parties text[];
source_1_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_8_present boolean := false; source_fact_8_project text; source_fact_8_owner text; source_fact_8_parties text[];
source_2_present boolean := false;
source_fact_4_exists boolean := false;
source_fact_10_present boolean := false; source_fact_10_project text; source_fact_10_owner text; source_fact_10_parties text[];
source_3_present boolean := false;
source_fact_3_exists boolean := false;
source_fact_9_present boolean := false; source_fact_9_project text; source_fact_9_owner text; source_fact_9_parties text[];
source_4_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_11_present boolean := false; source_fact_11_project text; source_fact_11_owner text; source_fact_11_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if true then
if (t.kind = 'issue') and (t.id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.id) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_7.present, false), source_home_7.project, source_home_7.owner, source_home_7.parties into source_0_present, source_fact_1_exists, source_fact_7_present, source_fact_7_project, source_fact_7_owner, source_fact_7_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_7 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'document') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.artifacts p where (p.id::text = t.id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = t.id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_8.present, false), source_home_8.project, source_home_8.owner, source_home_8.parties into source_1_present, source_fact_2_exists, source_fact_8_present, source_fact_8_project, source_fact_8_owner, source_fact_8_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_8 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'ask') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.asks p where (p.id::text = t.id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_10.present, false), source_home_10.project, source_home_10.owner, source_home_10.parties into source_2_present, source_fact_4_exists, source_fact_10_present, source_fact_10_project, source_fact_10_owner, source_fact_10_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_10 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'comment') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.comments p where (p.id::text = t.id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_9.present, false), source_home_9.project, source_home_9.owner, source_home_9.parties into source_3_present, source_fact_3_exists, source_fact_9_present, source_fact_9_project, source_fact_9_owner, source_fact_9_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_9 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'message') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.messages p where (p.id::text = t.id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_11.present, false), source_home_11.project, source_home_11.owner, source_home_11.parties into source_4_present, source_fact_0_values, source_fact_5_exists, source_fact_6_required, source_fact_6_parties, source_fact_11_present, source_fact_11_project, source_fact_11_owner, source_fact_11_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_11 on true;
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
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present union all select 1 as place, (source_fact_8_project)::text as project, (source_fact_8_owner)::text as owner, (source_fact_8_parties)::text[] as parties where source_fact_8_present union all select 2 as place, (source_fact_9_project)::text as project, (source_fact_9_owner)::text as owner, (source_fact_9_parties)::text[] as parties where source_fact_9_present union all select 3 as place, (source_fact_10_project)::text as project, (source_fact_10_owner)::text as owner, (source_fact_10_parties)::text[] as parties where source_fact_10_present union all select 4 as place, (source_fact_11_project)::text as project, (source_fact_11_owner)::text as owner, (source_fact_11_parties)::text[] as parties where source_fact_11_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.search_items_row_security_stamp() from public;
create or replace function public.search_text_versions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.search_text_versions%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_3_present boolean := false; source_fact_3_project text; source_fact_3_owner text; source_fact_3_parties text[];
source_1_present boolean := false;
source_fact_4_present boolean := false; source_fact_4_project text; source_fact_4_owner text; source_fact_4_parties text[];
source_2_present boolean := false;
source_fact_5_present boolean := false; source_fact_5_project text; source_fact_5_owner text; source_fact_5_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.subject_project is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if true then
if (t.project_key) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties into source_0_present, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'ask') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.asks p where (p.id::text = t.id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_4.present, false), source_home_4.project, source_home_4.owner, source_home_4.parties into source_1_present, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_4 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'comment') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.comments p where (p.id::text = t.id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_5.present, false), source_home_5.project, source_home_5.owner, source_home_5.parties into source_2_present, source_fact_5_present, source_fact_5_project, source_fact_5_owner, source_fact_5_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_5 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'message') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.messages p where (p.id::text = t.id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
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
select * into k from (select home.project as key_subject_project, case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.project_key = '' and not (exists (select from public.asks p where t.kind = 'ask' and p.id::text = t.id) or exists (select from public.comments p where t.kind = 'comment' and p.id::text = t.id))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.project_key = '' and not (exists (select from public.asks p where t.kind = 'ask' and p.id::text = t.id) or exists (select from public.comments p where t.kind = 'comment' and p.id::text = t.id))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present union all select 1 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 2 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.subject_project := k.key_subject_project;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.search_text_versions_row_security_stamp() from public;
create or replace function public.user_agent_thread_dismissed_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.user_agent_thread_dismissed%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_present boolean := false; source_fact_3_project text; source_fact_3_owner text; source_fact_3_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.message_id is distinct from old.message_id); copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id)) then
if (t.message_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) then
    perform 1 from public.messages p where (p.id = t.message_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.message_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.message_id is not null) and not source_0_present then
  raise exception 'the named parent of user_agent_thread_dismissed is missing' using errcode = 'foreign_key_violation';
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present) homes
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
revoke all on function public.user_agent_thread_dismissed_row_security_stamp() from public;
create or replace function public.user_threads_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.user_threads%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_6_present boolean := false; source_fact_6_project text; source_fact_6_owner text; source_fact_6_parties text[];
source_1_present boolean := false;
source_fact_3_present boolean := false; source_fact_3_project text; source_fact_3_owner text; source_fact_3_parties text[];
source_2_present boolean := false;
source_fact_4_present boolean := false; source_fact_4_project text; source_fact_4_owner text; source_fact_4_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_5_present boolean := false; source_fact_5_project text; source_fact_5_owner text; source_fact_5_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if true then
if (t.project_key) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_6.present, false), source_home_6.project, source_home_6.owner, source_home_6.parties into source_0_present, source_fact_6_present, source_fact_6_project, source_fact_6_owner, source_fact_6_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_6 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.thread_id is distinct from old.thread_id)) then
if (t.kind = 'ask') and (t.thread_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.thread_id is distinct from old.thread_id) then
    perform 1 from public.asks p where (p.id = t.thread_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.thread_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties into source_1_present, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.thread_id is distinct from old.thread_id)) then
if (t.kind = 'comment') and (t.thread_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.thread_id is distinct from old.thread_id) then
    perform 1 from public.comments p where (p.id = t.thread_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.thread_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_4.present, false), source_home_4.project, source_home_4.owner, source_home_4.parties into source_2_present, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_4 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.thread_id is distinct from old.thread_id)) then
if (t.kind = 'message') and (t.thread_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.thread_id is distinct from old.thread_id) then
    perform 1 from public.messages p where (p.id = t.thread_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.thread_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_5.present, false), source_home_5.project, source_home_5.owner, source_home_5.parties into source_3_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_5_present, source_fact_5_project, source_fact_5_owner, source_fact_5_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_5 on true;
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
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present union all select 1 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 2 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present union all select 3 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present union all select 4 as place, (null::text)::text as project, ('person:' || t.login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.login)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.user_threads_row_security_stamp() from public;
create or replace function public.word_questions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.word_questions%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_5_present boolean := false; source_fact_5_project text; source_fact_5_owner text; source_fact_5_parties text[];
source_1_present boolean := false;
source_fact_3_present boolean := false; source_fact_3_project text; source_fact_3_owner text; source_fact_3_parties text[];
source_2_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_4_present boolean := false; source_fact_4_project text; source_fact_4_owner text; source_fact_4_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if true then
if (t.project) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_5.present, false), source_home_5.project, source_home_5.owner, source_home_5.parties into source_0_present, source_fact_5_present, source_fact_5_project, source_fact_5_owner, source_fact_5_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_5 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source is distinct from old.source or new.text_key is distinct from old.text_key)) then
if (t.source = 'define') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source is distinct from old.source or new.text_key is distinct from old.text_key) then
    perform 1 from public.definitions p where ('define:' || p.id::text = t.text_key) and (p.id = (case when (substr(t.text_key, 8)) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (substr(t.text_key, 8))::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project from public.definitions p where ('define:' || p.id::text = t.text_key) and (p.id = (case when (substr(t.text_key, 8)) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (substr(t.text_key, 8))::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties into source_1_present, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.event_id is distinct from old.event_id or new.source is distinct from old.source)) then
if (t.source = 'event') and (t.event_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.event_id is distinct from old.event_id or new.source is distinct from old.source) then
    perform 1 from public.events p where (p.id = t.event_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.events p where (p.id = t.event_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_4.present, false), source_home_4.project, source_home_4.owner, source_home_4.parties into source_2_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_4 on true;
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
select * into k from (select home.project as key_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present union all select 1 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 2 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present union all select 3 as place, (null::text)::text as project, (case when t.person is null then 'deployment' else 'person:' || t.person end)::text as owner, (array(select distinct person from unnest(array[(case when t.person is null then 'deployment' else 'person:' || t.person end)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project := k.key_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.word_questions_row_security_stamp() from public;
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
source_fact_33_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_2_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_34_exists boolean := false;
source_fact_41_exists boolean := false;
source_fact_42_required boolean := false; source_fact_42_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_fact_38_required boolean := false; source_fact_38_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_6_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_7_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_8_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_9_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_18_values text[] := '{}'::text[];
source_fact_31_exists boolean := false;
source_fact_46_required boolean := false; source_fact_46_parties text[] := '{}'::text[];
source_10_present boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_32_exists boolean := false;
source_11_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_12_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_16_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_fact_44_required boolean := false; source_fact_44_parties text[] := '{}'::text[];
source_13_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_17_values text[] := '{}'::text[];
source_fact_30_exists boolean := false;
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];
source_fact_45_required boolean := false; source_fact_45_parties text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_48_present boolean := false; source_fact_48_project text; source_fact_48_owner text; source_fact_48_parties text[];
source_15_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_16_present boolean := false;
source_fact_15_values text[] := '{}'::text[];
source_fact_19_values text[] := '{}'::text[];
source_fact_35_exists boolean := false;
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];
source_fact_47_required boolean := false; source_fact_47_parties text[] := '{}'::text[];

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
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_13_values, source_fact_33_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') and (t.to_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_2_values, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_14_values, source_fact_34_exists, source_fact_41_exists, source_fact_42_required, source_fact_42_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_3_values, source_fact_23_exists, source_fact_37_required, source_fact_37_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_4_values, source_fact_24_exists, source_fact_38_required, source_fact_38_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_5_present, source_fact_7_values, source_fact_27_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_6_present, source_fact_8_values, source_fact_28_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_7_present, source_fact_5_values, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_8_present, source_fact_6_values, source_fact_26_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_9_present, source_fact_11_values, source_fact_18_values, source_fact_31_exists, source_fact_46_required, source_fact_46_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_10_present, source_fact_12_values, source_fact_32_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_1_values, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_12_present, source_fact_9_values, source_fact_16_values, source_fact_29_exists, source_fact_39_required, source_fact_39_parties, source_fact_44_required, source_fact_44_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_10_values, source_fact_17_values, source_fact_30_exists, source_fact_40_required, source_fact_40_parties, source_fact_45_required, source_fact_45_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind) is not null and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    perform 1 from public.workflow_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.workflow_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_48.present, false), source_home_48.project, source_home_48.owner, source_home_48.parties into source_14_present, source_fact_48_present, source_fact_48_project, source_fact_48_owner, source_fact_48_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_48 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind) is not null and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.workflow_nodes p where (p.kind = t.to_kind) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.workflow_nodes p where (p.kind = t.to_kind) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_15_present, source_fact_0_values, source_fact_20_exists, source_fact_36_required, source_fact_36_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_16_present, source_fact_15_values, source_fact_19_values, source_fact_35_exists, source_fact_43_required, source_fact_43_parties, source_fact_47_required, source_fact_47_parties;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_21_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_21_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_41_exists union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_41_exists union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_41_exists union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_48_project)::text as project, (source_fact_48_owner)::text as owner, (source_fact_48_parties)::text[] as parties where source_fact_48_present union all select 1 as place, (null::text)::text as project, (case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties ) homes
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
source_fact_22_exists boolean := false;
source_1_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_35_exists boolean := false;
source_2_present boolean := false;
source_fact_49_present boolean := false; source_fact_49_project text; source_fact_49_owner text; source_fact_49_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_4_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_5_present boolean := false;
source_fact_15_values text[] := '{}'::text[];
source_fact_36_exists boolean := false;
source_fact_42_exists boolean := false;
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_50_present boolean := false; source_fact_50_project text; source_fact_50_owner text; source_fact_50_parties text[];
source_7_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_fact_38_required boolean := false; source_fact_38_parties text[] := '{}'::text[];
source_8_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_9_present boolean := false;
source_fact_51_present boolean := false; source_fact_51_project text; source_fact_51_owner text; source_fact_51_parties text[];
source_10_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_11_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_12_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_13_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_14_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_19_values text[] := '{}'::text[];
source_fact_32_exists boolean := false;
source_fact_47_required boolean := false; source_fact_47_parties text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_33_exists boolean := false;
source_16_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_34_exists boolean := false;
source_17_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_17_values text[] := '{}'::text[];
source_fact_30_exists boolean := false;
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];
source_fact_45_required boolean := false; source_fact_45_parties text[] := '{}'::text[];
source_18_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_18_values text[] := '{}'::text[];
source_fact_31_exists boolean := false;
source_fact_41_required boolean := false; source_fact_41_parties text[] := '{}'::text[];
source_fact_46_required boolean := false; source_fact_46_parties text[] := '{}'::text[];
source_19_present boolean := false;
source_fact_16_values text[] := '{}'::text[];
source_fact_20_values text[] := '{}'::text[];
source_fact_37_exists boolean := false;
source_fact_44_required boolean := false; source_fact_44_parties text[] := '{}'::text[];
source_fact_48_required boolean := false; source_fact_48_parties text[] := '{}'::text[];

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
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.suggested_project_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_1_values, source_fact_22_exists;
end if;
end if;
if true then
if (t.suggested_kind = 'project') and (t.suggested_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.suggested_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_1_present, source_fact_14_values, source_fact_35_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.source_issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.source_issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.source_issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_49.present, false), source_home_49.project, source_home_49.owner, source_home_49.parties into source_2_present, source_fact_49_present, source_fact_49_project, source_fact_49_owner, source_fact_49_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_49 on true;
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
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.suggested_issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_3_present, source_fact_0_values, source_fact_21_exists;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.suggested_issue_key is not null) and not source_3_present then
  raise exception 'the named parent of write_suggestions is missing' using errcode = 'foreign_key_violation';
end if;
if true then
if (t.suggested_kind = 'issue') and (t.suggested_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.suggested_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_4_present, source_fact_2_values, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'session') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.suggested_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.suggested_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_5_present, source_fact_15_values, source_fact_36_exists, source_fact_42_exists, source_fact_43_required, source_fact_43_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_artifact_id is distinct from old.source_artifact_id)) then
if (t.source_artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_artifact_id is distinct from old.source_artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.source_artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.source_artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_50.present, false), source_home_50.project, source_home_50.owner, source_home_50.parties into source_6_present, source_fact_50_present, source_fact_50_project, source_fact_50_owner, source_fact_50_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_50 on true;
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
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_7_present, source_fact_3_values, source_fact_24_exists, source_fact_38_required, source_fact_38_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.suggested_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.suggested_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_8_present, source_fact_4_values, source_fact_25_exists, source_fact_39_required, source_fact_39_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_ask_id is distinct from old.source_ask_id)) then
if (t.source_ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_ask_id is distinct from old.source_ask_id) then
    perform 1 from public.asks p where (p.id = t.source_ask_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.source_ask_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_51.present, false), source_home_51.project, source_home_51.owner, source_home_51.parties into source_9_present, source_fact_51_present, source_fact_51_project, source_fact_51_owner, source_fact_51_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_51 on true;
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
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.suggested_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_10_present, source_fact_7_values, source_fact_28_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.suggested_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_8_values, source_fact_29_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'comment') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.comments p where (p.id::text = t.suggested_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.suggested_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_12_present, source_fact_5_values, source_fact_26_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.suggested_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_13_present, source_fact_6_values, source_fact_27_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'result') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.check_results p where (p.id::text = t.suggested_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.suggested_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_14_present, source_fact_11_values, source_fact_19_values, source_fact_32_exists, source_fact_47_required, source_fact_47_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.suggested_id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.suggested_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_15_present, source_fact_12_values, source_fact_33_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'handoff') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.suggested_id) and (p.id = (case when (t.suggested_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.suggested_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.suggested_id) and (p.id = (case when (t.suggested_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.suggested_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_16_present, source_fact_13_values, source_fact_34_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'message') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.messages p where (p.id::text = t.suggested_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.suggested_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_17_present, source_fact_9_values, source_fact_17_values, source_fact_30_exists, source_fact_40_required, source_fact_40_parties, source_fact_45_required, source_fact_45_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.suggested_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_18_present, source_fact_10_values, source_fact_18_values, source_fact_31_exists, source_fact_41_required, source_fact_41_parties, source_fact_46_required, source_fact_46_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end) and (p.id = t.suggested_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.graph_nodes p where (p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end) and (p.id = t.suggested_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_19_present, source_fact_16_values, source_fact_20_values, source_fact_37_exists, source_fact_44_required, source_fact_44_parties, source_fact_48_required, source_fact_48_parties;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_36_exists and not source_fact_37_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_36_exists and not source_fact_37_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_42_exists union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_42_exists union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_42_exists union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_49_project)::text as project, (source_fact_49_owner)::text as owner, (source_fact_49_parties)::text[] as parties where source_fact_49_present union all select 1 as place, (source_fact_50_project)::text as project, (source_fact_50_owner)::text as owner, (source_fact_50_parties)::text[] as parties where source_fact_50_present union all select 2 as place, (source_fact_51_project)::text as project, (source_fact_51_owner)::text as owner, (source_fact_51_parties)::text[] as parties where source_fact_51_present) homes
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
declare started text[]; tuple_count bigint;
begin
if tg_op = 'INSERT' then
select count(*) into tuple_count from (
  select seq from public.graph_tuples where to_kind = 'session' and to_id = new.id
  union all
  select seq from public.graph_tuples where from_kind = 'session' and from_id = new.id and to_kind <> 'value'
    and not (to_kind = 'session' and to_id = new.id)
  limit 201
) named_tuples;
if tuple_count > 200 or exists (select from public.session_tuple_marks where session_id = new.id) then
  insert into public.session_tuple_marks (session_id) values (new.id)
  on conflict (session_id) do update set place = 'to', after_kind = null, after_at = null, after_seq = null, done = 0,
    made_at = least(session_tuple_marks.made_at, excluded.made_at);
end if;
if tg_op = 'INSERT' then
  perform 1 from public.events t, (select (new).*) p where (t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id')) and not (((t.subject_project is null and t.owner is null) or t.target_project_keys is null) or t.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and (t.source_rule_required is null or t.words_unread is null)) order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (new).*) p where (t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id')) and not (((t.subject_project is null and t.owner is null) or t.target_project_keys is null) or t.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and (t.source_rule_required is null or t.words_unread is null));
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where ((t.from_kind = 'session' and p.id = t.from_id) or (t.to_kind = 'session' and p.id = t.to_id)) and not ((t.project_key is null and t.owner is null) or t.target_project_keys is null);
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'session' and p.id = t.to_id) and not ((t.project_key is null) or t.target_project_keys is null);
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'session' and p.id = t.to_id) and not ((t.project_key is null and t.owner is null) or t.target_project_keys is null);
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'session' and p.id = t.to_id) and not ((t.project_key is null) or t.target_project_keys is null);
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'session' and p.id = t.to_id) and not ((t.project_key is null and t.owner is null) or t.target_project_keys is null);
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where (t.kind = 'session' and p.id = t.id) and not ((t.subject_project is null and t.owner is null) or t.target_project_keys is null) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (t.kind = 'session' and p.id = t.id) and not ((t.subject_project is null and t.owner is null) or t.target_project_keys is null);
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'session' and p.id = t.to_id) and not ((t.project_key is null and t.owner is null) or t.target_project_keys is null);
update public.session_owners t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.session_id) and not (t.project_key is null and t.owner is null);
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (t.suggested_kind = 'session' and p.id = t.suggested_id) and not ((t.project_key is null and t.owner is null) or t.target_project_keys is null);
if not exists (select from public.session_tuple_marks where session_id = new.id) then
  update public.graph_tuples set project_key = project_key
  where (to_kind = 'session' and to_id = new.id)
     or (from_kind = 'session' and from_id = new.id and to_kind <> 'value');
end if;
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.agent_sessions held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'graph_tuples' = any(started)) then
select count(*) into tuple_count from (
  select seq from public.graph_tuples where to_kind = 'session' and to_id = new.id
  union all
  select seq from public.graph_tuples where from_kind = 'session' and from_id = new.id and to_kind <> 'value'
    and not (to_kind = 'session' and to_id = new.id)
  limit 201
) named_tuples;
if tuple_count > 200 or exists (select from public.session_tuple_marks where session_id = new.id) then
  insert into public.session_tuple_marks (session_id) values (new.id)
  on conflict (session_id) do update set place = 'to', after_kind = null, after_at = null, after_seq = null, done = 0,
    made_at = least(session_tuple_marks.made_at, excluded.made_at);
end if;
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
if (started is null or 'graph_tuples' = any(started)) then
if not exists (select from public.session_tuple_marks where session_id = new.id) then
  update public.graph_tuples set project_key = project_key
  where (to_kind = 'session' and to_id = new.id)
     or (from_kind = 'session' and from_id = new.id and to_kind <> 'value');
end if;
end if;
end if;
return null;
end
$$;
revoke all on function public.agent_sessions_row_security_propagate() from public;
create or replace function public.deploys_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.events t, (select (new).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.id::text and t.type = 'deploy.written' and p.id::text = t.payload ->> 'id' and p.id = (case when (t.payload ->> 'id') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'id')::bigint end)) or ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.commit_sha and t.type = 'deploy.recorded' and lower(p.repo) = lower(t.payload ->> 'repo') and p.program = t.payload ->> 'program' and p.commit_sha = t.payload ->> 'commit') order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (new).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.id::text and t.type = 'deploy.written' and p.id::text = t.payload ->> 'id' and p.id = (case when (t.payload ->> 'id') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'id')::bigint end)) or ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.commit_sha and t.type = 'deploy.recorded' and lower(p.repo) = lower(t.payload ->> 'repo') and p.program = t.payload ->> 'program' and p.commit_sha = t.payload ->> 'commit');
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.commit_sha is distinct from old.commit_sha or new.id is distinct from old.id or new.program is distinct from old.program or new.repo is distinct from old.repo) then return null; end if;
  perform 1 from public.deploys held where held.ctid = new.ctid for update;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'events' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.commit_sha is distinct from old.commit_sha or new.id is distinct from old.id or new.program is distinct from old.program or new.repo is distinct from old.repo) then
  perform 1 from public.events t, (select (new).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.id::text and t.type = 'deploy.written' and p.id::text = t.payload ->> 'id' and p.id = (case when (t.payload ->> 'id') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'id')::bigint end)) or ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.commit_sha and t.type = 'deploy.recorded' and lower(p.repo) = lower(t.payload ->> 'repo') and p.program = t.payload ->> 'program' and p.commit_sha = t.payload ->> 'commit') order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (new).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.id::text and t.type = 'deploy.written' and p.id::text = t.payload ->> 'id' and p.id = (case when (t.payload ->> 'id') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'id')::bigint end)) or ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.commit_sha and t.type = 'deploy.recorded' and lower(p.repo) = lower(t.payload ->> 'repo') and p.program = t.payload ->> 'program' and p.commit_sha = t.payload ->> 'commit');
end if;
if (new.commit_sha is distinct from old.commit_sha or new.id is distinct from old.id or new.program is distinct from old.program or new.repo is distinct from old.repo) and (started is null or 'events' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.commit_sha is distinct from old.commit_sha or new.id is distinct from old.id or new.program is distinct from old.program or new.repo is distinct from old.repo) then
  perform 1 from public.events t, (select (old).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.id::text and t.type = 'deploy.written' and p.id::text = t.payload ->> 'id' and p.id = (case when (t.payload ->> 'id') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'id')::bigint end)) or ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.commit_sha and t.type = 'deploy.recorded' and lower(p.repo) = lower(t.payload ->> 'repo') and p.program = t.payload ->> 'program' and p.commit_sha = t.payload ->> 'commit') order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (old).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.id::text and t.type = 'deploy.written' and p.id::text = t.payload ->> 'id' and p.id = (case when (t.payload ->> 'id') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'id')::bigint end)) or ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.commit_sha and t.type = 'deploy.recorded' and lower(p.repo) = lower(t.payload ->> 'repo') and p.program = t.payload ->> 'program' and p.commit_sha = t.payload ->> 'commit');
end if;
end if;
return null;
end
$$;
revoke all on function public.deploys_row_security_propagate() from public;
create or replace function public.events_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.events held where held.ctid = new.ctid for update;
  if old.subject_project is null and old.owner is null and (new.subject_project is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'outbox_role_copy_expiries' = any(started)) then
update public.outbox_role_copy_expiries t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.event_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'outbox_role_copy_expiries' = any(started)) then
update public.outbox_role_copy_expiries t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.event_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'project_access_changes' = any(started)) then
update public.project_access_changes t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.event_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'project_access_changes' = any(started)) then
update public.project_access_changes t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.event_id;
end if;
if (started is null or 'word_questions' = any(started)) then
update public.word_questions t set "project" = t."project" from (select (new).*) p where t.source = 'event' and p.id = t.event_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'word_questions' = any(started)) then
update public.word_questions t set "project" = t."project" from (select (old).*) p where t.source = 'event' and p.id = t.event_id;
end if;
end if;
return null;
end
$$;
revoke all on function public.events_row_security_propagate() from public;
create or replace function public.pull_request_item_heads_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
  started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
if tg_op = 'INSERT' then
  perform 1 from public.delivery_runs t, (select (new).*) p where (t.pr_number is null and p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('delivery_runs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null)) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (t.pr_number is null and p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('delivery_runs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.ci_workflow_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('ci_workflow_runs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('merge_window_merge_groups' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
if tg_op = 'INSERT' then
  perform 1 from public.merge_bot_stagings t, (select (new).*) p where (p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('merge_bot_stagings' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null)) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('merge_bot_stagings' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
if tg_op = 'INSERT' then
  perform 1 from public.deploys t, (select (new).*) p where (p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('deploys' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null)) order by t.id for update of t;
end if;
update public.deploys t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('deploys' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.branch_commits t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('branch_commits' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.ci_check_map_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('ci_check_map_heads' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.ci_check_maps t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('ci_check_maps' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.ci_check_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('ci_check_runs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.ci_check_suites t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('ci_check_suites' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.ci_commit_statuses t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('ci_commit_statuses' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.ci_workflow_jobs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('ci_workflow_jobs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.commit_holds t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) or (p.head_sha = t.merge_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))) and ('commit_holds' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.commit_pull_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('commit_pull_reads' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((p.head_sha = t.group_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) or (t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))) and ('merge_bot_run_causes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('merge_bot_staging_cancels' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('merge_bot_staging_pushes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('merge_bot_tree_checks' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then return null; end if;
  perform 1 from public.pull_request_item_heads held where held.ctid = new.ctid for update;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (new).*) p where t.pr_number is null and p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.pr_number is null and p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (old).*) p where t.pr_number is null and p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.pr_number is null and p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'ci_workflow_runs' = any(started)) then
update public.ci_workflow_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_workflow_runs' = any(started)) then
update public.ci_workflow_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'merge_window_merge_groups' = any(started)) then
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_window_merge_groups' = any(started)) then
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (new).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (old).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'deploys' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.deploys t, (select (new).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) order by t.id for update of t;
end if;
update public.deploys t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'deploys' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.deploys t, (select (old).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) order by t.id for update of t;
end if;
update public.deploys t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'branch_commits' = any(started)) then
update public.branch_commits t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'branch_commits' = any(started)) then
update public.branch_commits t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'ci_check_map_heads' = any(started)) then
update public.ci_check_map_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_check_map_heads' = any(started)) then
update public.ci_check_map_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'ci_check_maps' = any(started)) then
update public.ci_check_maps t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_check_maps' = any(started)) then
update public.ci_check_maps t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'ci_check_runs' = any(started)) then
update public.ci_check_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_check_runs' = any(started)) then
update public.ci_check_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'ci_check_suites' = any(started)) then
update public.ci_check_suites t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_check_suites' = any(started)) then
update public.ci_check_suites t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'ci_commit_statuses' = any(started)) then
update public.ci_commit_statuses t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_commit_statuses' = any(started)) then
update public.ci_commit_statuses t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'ci_workflow_jobs' = any(started)) then
update public.ci_workflow_jobs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_workflow_jobs' = any(started)) then
update public.ci_workflow_jobs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'commit_holds' = any(started)) then
update public.commit_holds t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) or (p.head_sha = t.merge_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'commit_holds' = any(started)) then
update public.commit_holds t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) or (p.head_sha = t.merge_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)));
end if;
if (started is null or 'commit_pull_reads' = any(started)) then
update public.commit_pull_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'commit_pull_reads' = any(started)) then
update public.commit_pull_reads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.group_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) or (t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (p.head_sha = t.group_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) or (t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)));
end if;
if (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
end if;
return null;
end
$$;
revoke all on function public.pull_request_item_heads_row_security_propagate() from public;
create or replace function public.pull_request_items_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
  started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
if tg_op = 'INSERT' then
  perform 1 from public.events t, (select (new).*) p where (((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = lower(t.payload ->> 'repo')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = lower(t.payload ->> 'repo') and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number))))) and ('events' = any(started) or not (((t.subject_project is null and t.owner is null) or t.target_project_keys is null) or t.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and (t.source_rule_required is null or t.words_unread is null))) order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (new).*) p where (((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = lower(t.payload ->> 'repo')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = lower(t.payload ->> 'repo') and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number))))) and ('events' = any(started) or not (((t.subject_project is null and t.owner is null) or t.target_project_keys is null) or t.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and (t.source_rule_required is null or t.words_unread is null)));
if tg_op = 'INSERT' then
  perform 1 from public.delivery_runs t, (select (new).*) p where (p.number = t.pr_number and p.repo = lower(t.repo)) and ('delivery_runs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null)) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.pr_number and p.repo = lower(t.repo)) and ('delivery_runs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)))) and ('merge_window_merge_groups' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
if tg_op = 'INSERT' then
  perform 1 from public.merge_bot_stagings t, (select (new).*) p where ((jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)))) and ('merge_bot_stagings' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null)) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)))) and ('merge_bot_stagings' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.pull_request and p.repo = lower(t.repo)) and ('ci_merged_head_runs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (t.kind = 'pull_request' and p.repo = lower(t.repo) and p.number::text = t.ref and p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) and ('delivery_changes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((jsonb_path_query_array(t.layers, '$[*].number')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)))) and ('merge_bot_merges' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('merge_bot_outcomes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('merge_bot_pull_request_claims' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((t.named @> array[p.number] or t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) or t.group_sha = any(array(select group_row.head_sha from public.merge_window_merge_groups group_row where substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text))) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)))) and ('merge_bot_run_causes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) and ('merge_bot_staging_cancels' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('merge_bot_staging_left' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) and ('merge_bot_staging_pushes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('merge_bot_tells' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((p.repo = lower(t.repo) and p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) or (p.number = t.number and p.repo = lower(t.repo))) and ('merge_bot_tree_checks' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('merge_window_events' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('merge_window_label_writes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((p.number = t.lower_pr and p.repo = lower(t.repo)) or (p.number = t.lender_pr and p.repo = lower(t.repo))) and ('merge_window_stack_lending' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_attribution_moves t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_attribution_moves' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_event_window_checks' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_former_heads' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_link_reads' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_reads_owed' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_reviews' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_window_checks' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_window_facts' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_window_files' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then return null; end if;
  perform 1 from public.pull_request_items held where held.ctid = new.ctid for update;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'events' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.events t, (select (new).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = lower(t.payload ->> 'repo')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = lower(t.payload ->> 'repo') and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number)))) order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (new).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = lower(t.payload ->> 'repo')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = lower(t.payload ->> 'repo') and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number))));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'events' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.events t, (select (old).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = lower(t.payload ->> 'repo')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = lower(t.payload ->> 'repo') and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number)))) order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (old).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = lower(t.payload ->> 'repo')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = lower(t.payload ->> 'repo') and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number))));
end if;
if (started is null or 'pull_request_item_heads' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.pull_request_item_heads t, (select (new).*) p where p.repo = t.repo and p.number = t.number order by t.repo, t.number, t.head_sha, t.head_ref, t.read_via for update of t;
end if;
update public.pull_request_item_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.number = t.number;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_item_heads' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.pull_request_item_heads t, (select (old).*) p where p.repo = t.repo and p.number = t.number order by t.repo, t.number, t.head_sha, t.head_ref, t.read_via for update of t;
end if;
update public.pull_request_item_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = t.repo and p.number = t.number;
end if;
if (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (new).*) p where p.number = t.pr_number and p.repo = lower(t.repo) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.pr_number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (old).*) p where p.number = t.pr_number and p.repo = lower(t.repo) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.pr_number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_window_merge_groups' = any(started)) then
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_merge_groups' = any(started)) then
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)));
end if;
if (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (new).*) p where (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number))) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (old).*) p where (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number))) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)));
end if;
if (started is null or 'ci_merged_head_runs' = any(started)) then
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.pull_request and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_merged_head_runs' = any(started)) then
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.pull_request and p.repo = lower(t.repo);
end if;
if (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.kind = 'pull_request' and p.repo = lower(t.repo) and p.number::text = t.ref and p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.kind = 'pull_request' and p.repo = lower(t.repo) and p.number::text = t.ref and p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end);
end if;
if (started is null or 'merge_bot_merges' = any(started)) then
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (jsonb_path_query_array(t.layers, '$[*].number')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_merges' = any(started)) then
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (jsonb_path_query_array(t.layers, '$[*].number')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)));
end if;
if (started is null or 'merge_bot_outcomes' = any(started)) then
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_outcomes' = any(started)) then
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_bot_pull_request_claims' = any(started)) then
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_pull_request_claims' = any(started)) then
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (t.named @> array[p.number] or t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) or t.group_sha = any(array(select group_row.head_sha from public.merge_window_merge_groups group_row where substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text))) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (t.named @> array[p.number] or t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) or t.group_sha = any(array(select group_row.head_sha from public.merge_window_merge_groups group_row where substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text))) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)));
end if;
if (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)));
end if;
if (started is null or 'merge_bot_staging_left' = any(started)) then
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_left' = any(started)) then
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)));
end if;
if (started is null or 'merge_bot_tells' = any(started)) then
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tells' = any(started)) then
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.repo = lower(t.repo) and p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) or (p.number = t.number and p.repo = lower(t.repo));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (p.repo = lower(t.repo) and p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) or (p.number = t.number and p.repo = lower(t.repo));
end if;
if (started is null or 'merge_window_events' = any(started)) then
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_events' = any(started)) then
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_window_label_writes' = any(started)) then
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_label_writes' = any(started)) then
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_window_stack_lending' = any(started)) then
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.lower_pr and p.repo = lower(t.repo)) or (p.number = t.lender_pr and p.repo = lower(t.repo));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_stack_lending' = any(started)) then
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (p.number = t.lower_pr and p.repo = lower(t.repo)) or (p.number = t.lender_pr and p.repo = lower(t.repo));
end if;
if (started is null or 'pull_request_attribution_moves' = any(started)) then
update public.pull_request_attribution_moves t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_attribution_moves' = any(started)) then
update public.pull_request_attribution_moves t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_event_window_checks' = any(started)) then
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_event_window_checks' = any(started)) then
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_former_heads' = any(started)) then
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_former_heads' = any(started)) then
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_link_reads' = any(started)) then
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_link_reads' = any(started)) then
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_reads_owed' = any(started)) then
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reads_owed' = any(started)) then
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_reviews' = any(started)) then
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reviews' = any(started)) then
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_window_checks' = any(started)) then
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_checks' = any(started)) then
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_window_facts' = any(started)) then
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_facts' = any(started)) then
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_window_files' = any(started)) then
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_files' = any(started)) then
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
end if;
return null;
end
$$;
revoke all on function public.pull_request_items_row_security_propagate() from public;
create or replace function public.dispatch_ask_event_keys(ask_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited')
     and t.payload->>'id' = any(ask_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_ask_event_keys(text[]) from public;
grant execute on function public.dispatch_ask_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_ask_state_event_keys(ask_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')
     and t.created_at > '-infinity'
     and t.payload->>'id' = any(ask_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_ask_state_event_keys(text[]) from public;
grant execute on function public.dispatch_ask_state_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_ask_follower_event_keys(ask_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type in ('ask.follower_added', 'ask.follower_removed')
     and t.payload->>'ask_id' = any(ask_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_ask_follower_event_keys(text[]) from public;
grant execute on function public.dispatch_ask_follower_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_approval_document_event_keys(document_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')
     and t.payload ? 'approval'
     and (jsonb_path_query_array(t.payload, '$.approval.documents[*].artifact_id') ||
          jsonb_path_query_array(t.payload, '$.approval.artifact_id')) ?| document_ids
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_approval_document_event_keys(text[]) from public;
grant execute on function public.dispatch_approval_document_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_comment_created_event_keys(comment_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type = 'comment.created'
     and t.payload->>'id' = any(comment_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_comment_created_event_keys(text[]) from public;
grant execute on function public.dispatch_comment_created_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_comment_state_event_keys(comment_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
     and t.payload->>'id' = any(comment_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_comment_state_event_keys(text[]) from public;
grant execute on function public.dispatch_comment_state_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_message_state_event_keys(message_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
     and t.payload->>'id' = any(message_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_message_state_event_keys(text[]) from public;
grant execute on function public.dispatch_message_state_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_artifact_version_event_keys(artifact_ids text[], version_numbers text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select found.id
    from (select distinct k.artifact, k.number from unnest(artifact_ids, version_numbers) k(artifact, number)) k
    cross join lateral (
      select t.id
        from public.events t
       where t.type = 'artifact.version'
         and t.payload->>'artifact_id' = k.artifact and t.payload->'version'->>'number' = k.number
         and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
       offset 0
    ) found
$$;
revoke all on function public.dispatch_artifact_version_event_keys(text[], text[]) from public;
grant execute on function public.dispatch_artifact_version_event_keys(text[], text[]) to dispatch_app;
create or replace function public.dispatch_artifact_renamed_event_keys(artifact_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type = 'artifact.renamed'
     and t.payload->'artifact'->>'id' = any(artifact_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_artifact_renamed_event_keys(text[]) from public;
grant execute on function public.dispatch_artifact_renamed_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_artifact_deleted_event_keys(artifact_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type in ('artifact.removed', 'artifact.restored')
     and t.payload->'artifact'->>'id' = any(artifact_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_artifact_deleted_event_keys(text[]) from public;
grant execute on function public.dispatch_artifact_deleted_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_issue_parent_event_keys(parent_keys text[], through timestamptz) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type in ('issue.created', 'issue.updated', 'issue.closed')
     and t.payload->>'parent' is not null
     and t.payload->>'parent' = any(parent_keys)
     and t.created_at <= through
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_issue_parent_event_keys(text[], timestamptz) from public;
grant execute on function public.dispatch_issue_parent_event_keys(text[], timestamptz) to dispatch_app;
create or replace function public.dispatch_issue_blocker_event_keys(blocker_key text, through timestamptz) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.type in ('issue.created', 'issue.updated', 'issue.closed')
     and t.payload->'blocked_by' @> jsonb_build_array(blocker_key)
     and t.created_at <= through
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_issue_blocker_event_keys(text, timestamptz) from public;
grant execute on function public.dispatch_issue_blocker_event_keys(text, timestamptz) to dispatch_app;
create or replace function public.dispatch_session_last_event_keys(session_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select newest.id
    from (select distinct s.id from unnest(session_ids) s(id)) s
    cross join lateral (
      select t.id
        from public.events t
       where t.actor->>'kind' = 'session' and t.actor->>'id' = s.id
         and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
       order by t.created_at desc
       limit 1
    ) newest
$$;
revoke all on function public.dispatch_session_last_event_keys(text[]) from public;
grant execute on function public.dispatch_session_last_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_session_failed_delivery_event_keys(session_id text, since timestamptz, through timestamptz) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.actor->>'kind' = 'session' and t.type = 'message.delivery' and t.payload->>'state' = 'failed'
     and t.actor->>'id' = session_id
     and t.created_at >= since and t.created_at <= through
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_session_failed_delivery_event_keys(text, timestamptz, timestamptz) from public;
grant execute on function public.dispatch_session_failed_delivery_event_keys(text, timestamptz, timestamptz) to dispatch_app;
create or replace function public.dispatch_session_write_event_keys(written_on text, session_id text, after_id bigint, left_out_comments text[], most integer) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.actor->>'kind' = 'session' and t.type in ('message.created', 'comment.created', 'ask.opened') and t.issue_key is not null
     and t.issue_key = written_on
     and t.actor->>'id' = session_id
     and t.id > after_id
     and (t.type <> 'comment.created' or not coalesce(split_part(t.payload->>'body', E'\n', 1) ~ any(left_out_comments), false))
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
   order by t.id desc
   limit most
$$;
revoke all on function public.dispatch_session_write_event_keys(text, text, bigint, text[], integer) from public;
grant execute on function public.dispatch_session_write_event_keys(text, text, bigint, text[], integer) to dispatch_app;
create or replace function public.dispatch_person_words_event_keys(topic text, since timestamptz, through timestamptz) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.actor->>'kind' = 'user' and t.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
     and t.published_destinations @> array[topic]
     and t.created_at >= since and t.created_at <= through
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_person_words_event_keys(text, timestamptz, timestamptz) from public;
grant execute on function public.dispatch_person_words_event_keys(text, timestamptz, timestamptz) to dispatch_app;
