-- The functions of the next file's triggers. They lock no table, so a refused try of its locks makes none of them again.
create or replace function public.graph_nodes_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.graph_nodes%rowtype;
begin
<<plain>>
declare
  own_project text;
  target_project text;
  source_project text;
  source_plain boolean;
begin
  exit plain when tg_op <> 'INSERT' or new.copied_project_keys is not null or new.copied_owner_required is not null or new.copied_parties is not null;
  t := new;
  exit plain when ((t.kind = 'session') and (t.id is not null));
  if ((t.kind = 'project')) then
  select p.key, p.key <> '' into source_project, source_plain from public.projects p where (p.key = t.id);
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  select p.key, p.key <> '' into source_project, source_plain from public.projects p where (p.key = t.project_key);
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  if ((t.kind = 'role')) then
  select p.key, p.key <> '' into source_project, source_plain from public.projects p where (p.key = substring(t.id from '^([A-Z][A-Z0-9]{1,9})\.[^.]+$'));
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind = 'role')) then
  select p.key, p.key <> '' into source_project, source_plain from public.projects p where (p.key = translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-([a-z][a-z0-9]{1,9})-.'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ'));
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind = 'role')) then
  select p.key, p.key <> '' into source_project, source_plain from public.projects p where (p.key = translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-[a-z0-9]+-([a-z][a-z0-9]{1,9})-[0-9]+-(?!controller$)[a-z][a-z0-9-]{0,31}$'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ'));
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind = 'artifact')) then
  select p.key, p.key <> '' into source_project, source_plain from public.projects p where (p.key = substring(t.id from '^([A-Z][A-Z0-9]{1,9})(?:-[0-9]+)?/'));
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind = 'role')) then
  select p.key, p.key <> '' and count(*) over () = 1 into source_project, source_plain from public.projects p where (p.key in (substring(t.id from '^([A-Z][A-Z0-9]{1,9})\.[^.]+$'), translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-([a-z][a-z0-9]{1,9})-.'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ'), translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-[a-z0-9]+-([a-z][a-z0-9]{1,9})-[0-9]+-(?!controller$)[a-z][a-z0-9-]{0,31}$'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')));
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.kind = 'issue')) then
  select p.project_key, p.project_key <> '' into source_project, source_plain from public.issues p where (p.key = t.id);
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind = 'session')) then
  perform 1 from public.agent_sessions p where (p.id = t.id) order by p.id for key share;
  select p.project_key, p.project_key <> '' and p.owner is null into source_project, source_plain from public.agent_sessions p where (p.id = t.id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_nodes' and fill.started_at is not null) then
      new.subject_project := null;
      new.owner := null;
      new.subject_parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind in ('artifact', 'document'))) then
  if strpos(t.id, '/') > 0 then
  perform 1 from public.artifacts p where (p.ref_key = t.id) order by p.id for key share;
  else
  perform 1 from public.artifacts p where (p.id::text = t.id) order by p.id for key share;
  end if;
  if strpos(t.id, '/') > 0 then
  select p.subject_project, p.subject_project <> '' and count(*) over () = 1 and p.owner is null into source_project, source_plain from public.artifacts p where (p.ref_key = t.id);
  else
  select p.subject_project, p.subject_project <> '' and count(*) over () = 1 and p.owner is null into source_project, source_plain from public.artifacts p where (p.id::text = t.id);
  end if;
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_nodes' and fill.started_at is not null) then
      new.subject_project := null;
      new.owner := null;
      new.subject_parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block'))) then
  perform 1 from public.artifacts p where (p.ref_key = split_part(t.id, '#', 1)) order by p.id for key share;
  select p.subject_project, p.subject_project <> '' and count(*) over () = 1 and p.owner is null into source_project, source_plain from public.artifacts p where (p.ref_key = split_part(t.id, '#', 1));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_nodes' and fill.started_at is not null) then
      new.subject_project := null;
      new.owner := null;
      new.subject_parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind = 'ask')) then
  perform 1 from public.asks p where (p.id::text = t.id) order by p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 into source_project, source_plain from public.asks p where (p.id::text = t.id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_nodes' and fill.started_at is not null) then
      new.subject_project := null;
      new.owner := null;
      new.subject_parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'ask/%')) then
  perform 1 from public.asks p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 into source_project, source_plain from public.asks p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_nodes' and fill.started_at is not null) then
      new.subject_project := null;
      new.owner := null;
      new.subject_parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind = 'comment')) then
  perform 1 from public.comments p where (p.id::text = t.id) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.comments p where (p.id::text = t.id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_nodes' and fill.started_at is not null) then
      new.subject_project := null;
      new.owner := null;
      new.subject_parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'comment/%')) then
  perform 1 from public.comments p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.comments p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_nodes' and fill.started_at is not null) then
      new.subject_project := null;
      new.owner := null;
      new.subject_parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind = 'result')) then
  perform 1 from public.check_results p where (p.id::text = t.id) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.check_results p where (p.id::text = t.id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_nodes' and fill.started_at is not null) then
      new.subject_project := null;
      new.owner := null;
      new.subject_parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind = 'component')) then
  select p.project_key, p.project_key <> '' and count(*) over () = 1 into source_project, source_plain from public.components p where (p.project_key || '/' || p.id = t.id);
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind = 'handoff')) then
  perform 1 from public.handoffs p where (p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) order by p.id for key share;
  select p.project_key, p.project_key <> '' into source_project, source_plain from public.handoffs p where (p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_nodes' and fill.started_at is not null) then
      new.subject_project := null;
      new.owner := null;
      new.subject_parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind = 'message')) then
  perform 1 from public.messages p where (p.id::text = t.id) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.messages p where (p.id::text = t.id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_nodes' and fill.started_at is not null) then
      new.subject_project := null;
      new.owner := null;
      new.subject_parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'message/%')) then
  perform 1 from public.messages p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.messages p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_nodes' and fill.started_at is not null) then
      new.subject_project := null;
      new.owner := null;
      new.subject_parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind = 'interaction')) then
  perform 1 from public.going_requests p where (p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) order by p.id for key share;
  select p.project_key, p.project_key <> '' and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.going_requests p where (p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_nodes' and fill.started_at is not null) then
      new.subject_project := null;
      new.owner := null;
      new.subject_parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind = 'interaction')) then
  perform 1 from public.going_runs p where (p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) order by p.id for key share;
  select p.project_key, p.project_key <> '' and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.going_runs p where (p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_nodes' and fill.started_at is not null) then
      new.subject_project := null;
      new.owner := null;
      new.subject_parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true;
  end if;
  exit plain when own_project is null;
  new.subject_project := own_project;
  new.owner := null;
  new.subject_parties := null;
  new.target_project_keys := case when target_project is null then '{}'::text[] else array[target_project] end;
  new.target_owner_required := false;
  new.target_parties := '{}'::text[];
  new.copied_project_keys := '{}'::text[];
  new.copied_owner_required := false;
  new.copied_parties := '{}'::text[];
  return new;
end plain;
declare
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_20_exists boolean := false;
source_fact_49_present boolean := false; source_fact_49_project text; source_fact_49_owner text; source_fact_49_parties text[];
source_1_present boolean := false;
source_fact_22_exists boolean := false;
source_fact_51_present boolean := false; source_fact_51_project text; source_fact_51_owner text; source_fact_51_parties text[];
source_2_present boolean := false;
source_fact_23_exists boolean := false;
source_fact_52_present boolean := false; source_fact_52_project text; source_fact_52_owner text; source_fact_52_parties text[];
source_3_present boolean := false;
source_fact_24_exists boolean := false;
source_fact_53_present boolean := false; source_fact_53_project text; source_fact_53_owner text; source_fact_53_parties text[];
source_4_present boolean := false;
source_fact_25_exists boolean := false;
source_fact_54_present boolean := false; source_fact_54_project text; source_fact_54_owner text; source_fact_54_parties text[];
source_5_present boolean := false;
source_fact_26_exists boolean := false;
source_fact_55_present boolean := false; source_fact_55_project text; source_fact_55_owner text; source_fact_55_parties text[];
source_6_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_7_present boolean := false;
source_fact_8_exists boolean := false;
source_fact_37_present boolean := false; source_fact_37_project text; source_fact_37_owner text; source_fact_37_parties text[];
source_8_present boolean := false;
source_fact_21_exists boolean := false;
source_fact_50_present boolean := false; source_fact_50_project text; source_fact_50_owner text; source_fact_50_parties text[];
source_9_present boolean := false;
source_fact_9_exists boolean := false;
source_fact_38_present boolean := false; source_fact_38_project text; source_fact_38_owner text; source_fact_38_parties text[];
source_10_present boolean := false;
source_fact_10_exists boolean := false;
source_fact_39_present boolean := false; source_fact_39_project text; source_fact_39_owner text; source_fact_39_parties text[];
source_11_present boolean := false;
source_fact_13_exists boolean := false;
source_fact_42_present boolean := false; source_fact_42_project text; source_fact_42_owner text; source_fact_42_parties text[];
source_12_present boolean := false;
source_fact_14_exists boolean := false;
source_fact_43_present boolean := false; source_fact_43_project text; source_fact_43_owner text; source_fact_43_parties text[];
source_13_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_30_required boolean := false; source_fact_30_parties text[] := '{}'::text[];
source_fact_40_present boolean := false; source_fact_40_project text; source_fact_40_owner text; source_fact_40_parties text[];
source_14_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_31_required boolean := false; source_fact_31_parties text[] := '{}'::text[];
source_fact_41_present boolean := false; source_fact_41_project text; source_fact_41_owner text; source_fact_41_parties text[];
source_15_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_17_exists boolean := false;
source_fact_34_required boolean := false; source_fact_34_parties text[] := '{}'::text[];
source_fact_46_present boolean := false; source_fact_46_project text; source_fact_46_owner text; source_fact_46_parties text[];
source_16_present boolean := false;
source_fact_18_exists boolean := false;
source_fact_47_present boolean := false; source_fact_47_project text; source_fact_47_owner text; source_fact_47_parties text[];
source_17_present boolean := false;
source_fact_19_exists boolean := false;
source_fact_48_present boolean := false; source_fact_48_project text; source_fact_48_owner text; source_fact_48_parties text[];
source_18_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_15_exists boolean := false;
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_fact_44_present boolean := false; source_fact_44_project text; source_fact_44_owner text; source_fact_44_parties text[];
source_19_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_16_exists boolean := false;
source_fact_33_required boolean := false; source_fact_33_parties text[] := '{}'::text[];
source_fact_45_present boolean := false; source_fact_45_project text; source_fact_45_owner text; source_fact_45_parties text[];
source_20_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_fact_56_present boolean := false; source_fact_56_project text; source_fact_56_owner text; source_fact_56_parties text[];
source_21_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) and (t.kind = 'session' and t.id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.id));
  end if;
end if;
if was_unfilled or tg_op = 'INSERT' or (new.id is distinct from old.id or new.kind is distinct from old.kind or new.project_key is distinct from old.project_key) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 1 as place, ((hashtext('issues') & -1024) | (hashtext(nullif(named.value, '')) & 1023)) as key from (select case when t.kind = 'issue' then t.id end as value) named where not exists (select from public.issues held where held.key = named.value) union all select 1 as place, ((hashtext('artifacts') & -1024) | (hashtext(nullif(named.value, '')) & 1023)) as key from (select case when t.kind in ('artifact', 'document') then t.id end as value) named where not exists (select from public.artifacts held where held.ref_key = named.value) union all select 1 as place, ((hashtext('projects') & -1024) | (hashtext(nullif(named.value, '')) & 1023)) as key from (select t.project_key as value) named where not exists (select from public.projects held where held.key = named.value) union all select 1 as place, ((hashtext('projects') & -1024) | (hashtext(nullif(named.value, '')) & 1023)) as key from (select case when t.kind = 'role' then substring(t.id from '^([A-Z][A-Z0-9]{1,9})\.[^.]+$') end as value) named where not exists (select from public.projects held where held.key = named.value) union all select 1 as place, ((hashtext('projects') & -1024) | (hashtext(nullif(named.value, '')) & 1023)) as key from (select case when t.kind = 'role' then translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-([a-z][a-z0-9]{1,9})-.'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ') end as value) named where not exists (select from public.projects held where held.key = named.value) union all select 1 as place, ((hashtext('projects') & -1024) | (hashtext(nullif(named.value, '')) & 1023)) as key from (select case when t.kind = 'role' then translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-[a-z0-9]+-([a-z][a-z0-9]{1,9})-[0-9]+-(?!controller$)[a-z][a-z0-9-]{0,31}$'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ') end as value) named where not exists (select from public.projects held where held.key = named.value)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if true then
if (t.kind = 'project') and (t.id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.id) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_49.present, false), source_home_49.project, source_home_49.owner, source_home_49.parties into source_0_present, source_fact_20_exists, source_fact_49_present, source_fact_49_project, source_fact_49_owner, source_fact_49_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_49 on true;
end if;
end if;
if true then
if (t.project_key) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project_key) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_51.present, false), source_home_51.project, source_home_51.owner, source_home_51.parties into source_1_present, source_fact_22_exists, source_fact_51_present, source_fact_51_project, source_fact_51_owner, source_fact_51_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_51 on true;
end if;
end if;
if true then
if (t.kind = 'role') then
  with source_rows as materialized (select p.key from public.projects p where (p.key = substring(t.id from '^([A-Z][A-Z0-9]{1,9})\.[^.]+$')) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_52.present, false), source_home_52.project, source_home_52.owner, source_home_52.parties into source_2_present, source_fact_23_exists, source_fact_52_present, source_fact_52_project, source_fact_52_owner, source_fact_52_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_52 on true;
end if;
end if;
if true then
if (t.kind = 'role') then
  with source_rows as materialized (select p.key from public.projects p where (p.key = translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-([a-z][a-z0-9]{1,9})-.'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_53.present, false), source_home_53.project, source_home_53.owner, source_home_53.parties into source_3_present, source_fact_24_exists, source_fact_53_present, source_fact_53_project, source_fact_53_owner, source_fact_53_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_53 on true;
end if;
end if;
if true then
if (t.kind = 'role') then
  with source_rows as materialized (select p.key from public.projects p where (p.key = translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-[a-z0-9]+-([a-z][a-z0-9]{1,9})-[0-9]+-(?!controller$)[a-z][a-z0-9-]{0,31}$'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_54.present, false), source_home_54.project, source_home_54.owner, source_home_54.parties into source_4_present, source_fact_25_exists, source_fact_54_present, source_fact_54_project, source_fact_54_owner, source_fact_54_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_54 on true;
end if;
end if;
if true then
if (t.kind = 'artifact') then
  with source_rows as materialized (select p.key from public.projects p where (p.key = substring(t.id from '^([A-Z][A-Z0-9]{1,9})(?:-[0-9]+)?/')) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_55.present, false), source_home_55.project, source_home_55.owner, source_home_55.parties into source_5_present, source_fact_26_exists, source_fact_55_present, source_fact_55_project, source_fact_55_owner, source_fact_55_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_55 on true;
end if;
end if;
if true then
if (t.kind = 'role') then
  with source_rows as materialized (select p.key from public.projects p where (p.key in (substring(t.id from '^([A-Z][A-Z0-9]{1,9})\.[^.]+$'), translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-([a-z][a-z0-9]{1,9})-.'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ'), translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-[a-z0-9]+-([a-z][a-z0-9]{1,9})-[0-9]+-(?!controller$)[a-z][a-z0-9-]{0,31}$'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ'))) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_6_present, source_fact_5_values, source_fact_27_exists;
end if;
end if;
if true then
if (t.kind = 'issue') and (t.id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.id) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_37.present, false), source_home_37.project, source_home_37.owner, source_home_37.parties into source_7_present, source_fact_8_exists, source_fact_37_present, source_fact_37_project, source_fact_37_owner, source_fact_37_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_37 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'session') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.agent_sessions p where (p.id = t.id) order by p.id for key share;
  end if;
  select true, coalesce((p.project_key is null and p.owner is null), false), true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[] into source_8_present, source_fact_21_exists, source_fact_50_present, source_fact_50_project, source_fact_50_owner, source_fact_50_parties from public.agent_sessions p where (p.id = t.id);
  if not found then source_8_present := false; source_fact_21_exists := false; source_fact_50_present := false; end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
  if strpos(t.id, '/') > 0 then
    perform 1 from public.artifacts p where (p.ref_key = t.id) order by p.id for key share;
  else
    perform 1 from public.artifacts p where (p.id::text = t.id) order by p.id for key share;
  end if;
  end if;
  if strpos(t.id, '/') > 0 then
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = t.id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_38.present, false), source_home_38.project, source_home_38.owner, source_home_38.parties into source_9_present, source_fact_9_exists, source_fact_38_present, source_fact_38_project, source_fact_38_owner, source_fact_38_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_38 on true;
  else
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = t.id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_38.present, false), source_home_38.project, source_home_38.owner, source_home_38.parties into source_9_present, source_fact_9_exists, source_fact_38_present, source_fact_38_project, source_fact_38_owner, source_fact_38_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_38 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_39.present, false), source_home_39.project, source_home_39.owner, source_home_39.parties into source_10_present, source_fact_10_exists, source_fact_39_present, source_fact_39_project, source_fact_39_owner, source_fact_39_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_39 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'ask') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.asks p where (p.id::text = t.id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_42.present, false), source_home_42.project, source_home_42.owner, source_home_42.parties into source_11_present, source_fact_13_exists, source_fact_42_present, source_fact_42_project, source_fact_42_owner, source_fact_42_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_42 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_43.present, false), source_home_43.project, source_home_43.owner, source_home_43.parties into source_12_present, source_fact_14_exists, source_fact_43_present, source_fact_43_project, source_fact_43_owner, source_fact_43_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_43 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'comment') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.comments p where (p.id::text = t.id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_40.present, false), source_home_40.project, source_home_40.owner, source_home_40.parties into source_13_present, source_fact_0_values, source_fact_11_exists, source_fact_30_required, source_fact_30_parties, source_fact_40_present, source_fact_40_project, source_fact_40_owner, source_fact_40_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_40 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_41.present, false), source_home_41.project, source_home_41.owner, source_home_41.parties into source_14_present, source_fact_1_values, source_fact_12_exists, source_fact_31_required, source_fact_31_parties, source_fact_41_present, source_fact_41_project, source_fact_41_owner, source_fact_41_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_41 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'result') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.check_results p where (p.id::text = t.id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_46.present, false), source_home_46.project, source_home_46.owner, source_home_46.parties into source_15_present, source_fact_4_values, source_fact_17_exists, source_fact_34_required, source_fact_34_parties, source_fact_46_present, source_fact_46_project, source_fact_46_owner, source_fact_46_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_46 on true;
end if;
end if;
if true then
if (t.kind = 'component') then
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_47.present, false), source_home_47.project, source_home_47.owner, source_home_47.parties into source_16_present, source_fact_18_exists, source_fact_47_present, source_fact_47_project, source_fact_47_owner, source_fact_47_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_47 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'handoff') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.handoffs p where (p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_48.present, false), source_home_48.project, source_home_48.owner, source_home_48.parties into source_17_present, source_fact_19_exists, source_fact_48_present, source_fact_48_project, source_fact_48_owner, source_fact_48_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_48 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'message') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.messages p where (p.id::text = t.id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_44.present, false), source_home_44.project, source_home_44.owner, source_home_44.parties into source_18_present, source_fact_2_values, source_fact_15_exists, source_fact_32_required, source_fact_32_parties, source_fact_44_present, source_fact_44_project, source_fact_44_owner, source_fact_44_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_44 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_45.present, false), source_home_45.project, source_home_45.owner, source_home_45.parties into source_19_present, source_fact_3_values, source_fact_16_exists, source_fact_33_required, source_fact_33_parties, source_fact_45_present, source_fact_45_project, source_fact_45_owner, source_fact_45_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_45 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'interaction') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.going_requests p where (p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_requests p where (p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_56.present, false), source_home_56.project, source_home_56.owner, source_home_56.parties into source_20_present, source_fact_6_values, source_fact_28_exists, source_fact_35_required, source_fact_35_parties, source_fact_56_present, source_fact_56_project, source_fact_56_owner, source_fact_56_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_56 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'interaction') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.going_runs p where (p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_runs p where (p.id::text = t.id) and (p.id = (case when (t.id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_21_present, source_fact_7_values, source_fact_29_exists, source_fact_36_required, source_fact_36_parties;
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
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_subject_parties, case when (not (not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (t.kind = 'interaction' and t.attributes ->> 'source' = 'going_requests') and not source_20_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (t.kind = 'interaction' and t.attributes ->> 'source' = 'going_requests') and not source_20_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (t.kind = 'interaction' and t.attributes ->> 'source' = 'going_requests') and not source_20_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_37_project)::text as project, (source_fact_37_owner)::text as owner, (source_fact_37_parties)::text[] as parties where source_fact_37_present union all select 1 as place, (source_fact_38_project)::text as project, (source_fact_38_owner)::text as owner, (source_fact_38_parties)::text[] as parties where source_fact_38_present union all select 2 as place, (source_fact_39_project)::text as project, (source_fact_39_owner)::text as owner, (source_fact_39_parties)::text[] as parties where source_fact_39_present union all select 3 as place, (source_fact_40_project)::text as project, (source_fact_40_owner)::text as owner, (source_fact_40_parties)::text[] as parties where source_fact_40_present union all select 4 as place, (source_fact_41_project)::text as project, (source_fact_41_owner)::text as owner, (source_fact_41_parties)::text[] as parties where source_fact_41_present union all select 5 as place, (source_fact_42_project)::text as project, (source_fact_42_owner)::text as owner, (source_fact_42_parties)::text[] as parties where source_fact_42_present union all select 6 as place, (source_fact_43_project)::text as project, (source_fact_43_owner)::text as owner, (source_fact_43_parties)::text[] as parties where source_fact_43_present union all select 7 as place, (source_fact_44_project)::text as project, (source_fact_44_owner)::text as owner, (source_fact_44_parties)::text[] as parties where source_fact_44_present union all select 8 as place, (source_fact_45_project)::text as project, (source_fact_45_owner)::text as owner, (source_fact_45_parties)::text[] as parties where source_fact_45_present union all select 9 as place, (source_fact_46_project)::text as project, (source_fact_46_owner)::text as owner, (source_fact_46_parties)::text[] as parties where source_fact_46_present union all select 10 as place, (source_fact_47_project)::text as project, (source_fact_47_owner)::text as owner, (source_fact_47_parties)::text[] as parties where source_fact_47_present union all select 11 as place, (source_fact_48_project)::text as project, (source_fact_48_owner)::text as owner, (source_fact_48_parties)::text[] as parties where source_fact_48_present union all select 12 as place, (source_fact_49_project)::text as project, (source_fact_49_owner)::text as owner, (source_fact_49_parties)::text[] as parties where source_fact_49_present union all select 13 as place, (source_fact_50_project)::text as project, (source_fact_50_owner)::text as owner, (source_fact_50_parties)::text[] as parties where source_fact_50_present union all select 14 as place, (source_fact_51_project)::text as project, (source_fact_51_owner)::text as owner, (source_fact_51_parties)::text[] as parties where source_fact_51_present union all select 15 as place, (source_fact_52_project)::text as project, (source_fact_52_owner)::text as owner, (source_fact_52_parties)::text[] as parties where source_fact_52_present union all select 16 as place, (source_fact_53_project)::text as project, (source_fact_53_owner)::text as owner, (source_fact_53_parties)::text[] as parties where source_fact_53_present union all select 17 as place, (source_fact_54_project)::text as project, (source_fact_54_owner)::text as owner, (source_fact_54_parties)::text[] as parties where source_fact_54_present union all select 18 as place, (source_fact_55_project)::text as project, (source_fact_55_owner)::text as owner, (source_fact_55_parties)::text[] as parties where source_fact_55_present union all select 19 as place, (source_fact_56_project)::text as project, (source_fact_56_owner)::text as owner, (source_fact_56_parties)::text[] as parties where source_fact_56_present union all select 20 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.kind = 'interaction' and t.attributes ->> 'source' = 'going_requests') and not source_20_present union all select 21 as place, (null::text)::text as project, (case when t.kind = 'session' then 'session:' || t.id when t.kind = 'person' then 'person:' || t.id when t.kind in ('attribute', 'supertag', 'lens_kind', 'role', 'page', 'priority') then 'deployment' else case t.made_by ->> 'kind' when 'session' then coalesce('session:' || nullif(t.made_by ->> 'id', ''), 'person:' || nullif(t.made_by ->> 'owner', ''), 'session:' || (t.made_by ->> 'id')) when 'user' then 'person:' || (t.made_by ->> 'id') else 'deployment' end end)::text as owner, (array(select distinct person from unnest(array[(case when t.kind = 'session' then 'session:' || t.id when t.kind = 'person' then 'person:' || t.id when t.kind in ('attribute', 'supertag', 'lens_kind', 'role', 'page', 'priority') then 'deployment' else case t.made_by ->> 'kind' when 'session' then coalesce('session:' || nullif(t.made_by ->> 'id', ''), 'person:' || nullif(t.made_by ->> 'owner', ''), 'session:' || (t.made_by ->> 'id')) when 'user' then 'person:' || (t.made_by ->> 'id') else 'deployment' end end)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.subject_parties := k.key_subject_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end;
end
$$;
revoke all on function public.graph_nodes_row_security_stamp() from public;
create or replace function public.graph_tuples_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.graph_tuples%rowtype;
begin
<<plain>>
declare
  own_project text;
  target_project text;
  source_project text;
  source_plain boolean;
begin
  exit plain when tg_op <> 'INSERT' or new.copied_project_keys is not null or new.copied_owner_required is not null or new.copied_parties is not null;
  t := new;
  exit plain when ((t.to_kind <> 'value') and (t.from_kind = 'session') and (t.from_id is not null)) or ((t.to_kind = 'session') and (t.to_id is not null)) or (((t.to_kind <> 'value' or t.from_kind in ('attestation', 'attestation_run', 'milestone', 'plan', 'priority', 'pull_request_attestation', 'step'))) and ('session' = t.from_kind) and (t.from_id is not null)) or ((t.to_kind <> 'value') and (not (t.to_kind = 'person' and t.kind in ('alias_of', 'answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by'))) and ('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (t.to_id is not null)) or ((t.from_kind = 'interaction') and (t.to_kind = 'value') and ('session' = t.from_kind) and (t.from_id is not null));
  if ((t.to_kind = 'project')) then
  select p.key, p.key <> '' into source_project, source_plain from public.projects p where (p.key = t.to_id);
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.asserted) and (t.to_kind = 'session') and (t.kind in ('answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by'))) then
  select p.key, p.key <> '' into source_project, source_plain from public.projects p where (coalesce(t.who, (select caused.actor from events caused where caused.id = t.source_event), '{}') ->> 'id' = t.to_id) and (p.key = coalesce(t.who, (select caused.actor from events caused where caused.id = t.source_event), '{}') ->> 'project');
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.from_kind = 'issue') and (t.to_kind = 'priority')) then
  select p.project_key, p.project_key <> '' into source_project, source_plain from public.issues p where (p.key = t.from_id);
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.to_kind = 'issue')) then
  select p.project_key, p.project_key <> '' into source_project, source_plain from public.issues p where (p.key = t.to_id);
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind <> 'value') and (t.from_kind = 'session')) then
  perform 1 from public.agent_sessions p where (p.id = t.from_id) and (not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)) order by p.id for key share;
  select p.project_key, p.project_key <> '' and p.owner is null into source_project, source_plain from public.agent_sessions p where (p.id = t.from_id) and (not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.to_kind = 'session')) then
  perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  select p.project_key, p.project_key <> '' and p.owner is null into source_project, source_plain from public.agent_sessions p where (p.id = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind in ('artifact', 'document'))) then
  if strpos(t.to_id, '/') > 0 then
  perform 1 from public.artifacts p where (p.ref_key = t.to_id) order by p.id for key share;
  else
  perform 1 from public.artifacts p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  if strpos(t.to_id, '/') > 0 then
  select p.subject_project, p.subject_project <> '' and count(*) over () = 1 and p.owner is null into source_project, source_plain from public.artifacts p where (p.ref_key = t.to_id);
  else
  select p.subject_project, p.subject_project <> '' and count(*) over () = 1 and p.owner is null into source_project, source_plain from public.artifacts p where (p.id::text = t.to_id);
  end if;
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block'))) then
  perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  select p.subject_project, p.subject_project <> '' and count(*) over () = 1 and p.owner is null into source_project, source_plain from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'ask')) then
  perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 into source_project, source_plain from public.asks p where (p.id::text = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%')) then
  perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 into source_project, source_plain from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'comment')) then
  perform 1 from public.comments p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.comments p where (p.id::text = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%')) then
  perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'result')) then
  perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.check_results p where (p.id::text = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'component')) then
  select p.project_key, p.project_key <> '' and count(*) over () = 1 into source_project, source_plain from public.components p where (p.project_key || '/' || p.id = t.to_id);
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'handoff')) then
  perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  select p.project_key, p.project_key <> '' into source_project, source_plain from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'message')) then
  perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.messages p where (p.id::text = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%')) then
  perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  perform 1 from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id for key share;
  select p.subject_project, p.subject_project <> '' and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required and p.state <> 'gone' and p.visibility = 'project' into source_project, source_plain from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true;
  if (((t.to_kind <> 'value' or t.from_kind in ('attestation', 'attestation_run', 'milestone', 'plan', 'priority', 'pull_request_attestation', 'step')))) or ((not (t.to_kind <> 'value' or t.from_kind in ('attestation', 'attestation_run', 'milestone', 'plan', 'priority', 'pull_request_attestation', 'step')))) then
  exit plain when source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.to_kind <> 'value') and (not (t.to_kind = 'person' and t.kind in ('alias_of', 'answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by')))) then
  perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  select p.subject_project, p.subject_project <> '' and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required and p.state <> 'gone' and p.visibility = 'project' into source_project, source_plain from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'graph_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  if found or (((t.to_kind in ('artifact', 'document')))) is not true then
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  end if;
  exit plain when own_project is null;
  new.project_key := own_project;
  new.owner := null;
  new.parties := null;
  new.target_project_keys := case when target_project is null then '{}'::text[] else array[target_project] end;
  new.target_owner_required := false;
  new.target_parties := '{}'::text[];
  new.copied_project_keys := '{}'::text[];
  new.copied_owner_required := false;
  new.copied_parties := '{}'::text[];
  return new;
end plain;
declare
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
marked_nobody boolean := false;
marked_every_project boolean := false;
source_0_present boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_36_exists boolean := false;
source_1_present boolean := false;
source_fact_22_values text[] := '{}'::text[];
source_fact_40_exists boolean := false;
source_2_present boolean := false;
source_fact_62_present boolean := false; source_fact_62_project text; source_fact_62_owner text; source_fact_62_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_4_present boolean := false;
source_fact_63_present boolean := false; source_fact_63_project text; source_fact_63_owner text; source_fact_63_parties text[];
source_5_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_37_exists boolean := false;
source_fact_50_exists boolean := false;
source_fact_51_required boolean := false; source_fact_51_parties text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_fact_44_required boolean := false; source_fact_44_parties text[] := '{}'::text[];
source_7_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_fact_45_required boolean := false; source_fact_45_parties text[] := '{}'::text[];
source_8_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_9_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_30_exists boolean := false;
source_10_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_15_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_fact_46_required boolean := false; source_fact_46_parties text[] := '{}'::text[];
source_fact_53_required boolean := false; source_fact_53_parties text[] := '{}'::text[];
source_11_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_16_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_fact_47_required boolean := false; source_fact_47_parties text[] := '{}'::text[];
source_fact_54_required boolean := false; source_fact_54_parties text[] := '{}'::text[];
source_12_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_19_values text[] := '{}'::text[];
source_fact_33_exists boolean := false;
source_fact_57_required boolean := false; source_fact_57_parties text[] := '{}'::text[];
source_13_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_34_exists boolean := false;
source_14_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_35_exists boolean := false;
source_15_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_17_values text[] := '{}'::text[];
source_fact_31_exists boolean := false;
source_fact_48_required boolean := false; source_fact_48_parties text[] := '{}'::text[];
source_fact_55_required boolean := false; source_fact_55_parties text[] := '{}'::text[];
source_16_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_18_values text[] := '{}'::text[];
source_fact_32_exists boolean := false;
source_fact_49_required boolean := false; source_fact_49_parties text[] := '{}'::text[];
source_fact_56_required boolean := false; source_fact_56_parties text[] := '{}'::text[];
source_17_present boolean := false;
source_fact_21_values text[] := '{}'::text[];
source_fact_39_exists boolean := false;
source_fact_59_required boolean := false; source_fact_59_parties text[] := '{}'::text[];
source_fact_61_present boolean := false; source_fact_61_project text; source_fact_61_owner text; source_fact_61_parties text[];
source_18_present boolean := false;
source_fact_42_exists boolean := false;
source_fact_64_present boolean := false; source_fact_64_project text; source_fact_64_owner text; source_fact_64_parties text[];
source_19_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_20_values text[] := '{}'::text[];
source_fact_38_exists boolean := false;
source_fact_52_required boolean := false; source_fact_52_parties text[] := '{}'::text[];
source_fact_58_required boolean := false; source_fact_58_parties text[] := '{}'::text[];
source_20_present boolean := false;
source_fact_43_exists boolean := false;
source_fact_65_values text[] := '{}'::text[];
source_fact_66_required boolean := false; source_fact_66_parties text[] := '{}'::text[];
source_21_present boolean := false;
source_fact_23_values text[] := '{}'::text[];
source_fact_41_exists boolean := false;
source_fact_60_required boolean := false; source_fact_60_parties text[] := '{}'::text[];
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := (new.from_kind is distinct from old.from_kind or new.from_id is distinct from old.from_id or new.to_kind is distinct from old.to_kind or new.to_id is distinct from old.to_id or new.who is distinct from old.who or new.source_event is distinct from old.source_event); copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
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
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind)) and ((t.to_kind <> 'value' or t.from_kind in ('attestation', 'attestation_run', 'milestone', 'plan', 'priority', 'pull_request_attestation', 'step')) and 'session' = t.from_kind and t.from_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.from_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.from_id));
  end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) and (t.to_kind <> 'value' and not (t.to_kind = 'person' and t.kind in ('alias_of', 'answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by')) and 'session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and t.to_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.to_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.to_id));
  end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind)) and (t.from_kind = 'interaction' and t.to_kind = 'value' and 'session' = t.from_kind and t.from_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.from_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.from_id));
  end if;
end if;
if was_unfilled or tg_op = 'INSERT' or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 1 as place, ((hashtext('issues') & -1024) | (hashtext(nullif(named.value, '')) & 1023)) as key from (select case when t.to_kind = 'issue' then t.to_id end as value) named where not exists (select from public.issues held where held.key = named.value) union all select 1 as place, ((hashtext('artifacts') & -1024) | (hashtext(nullif(named.value, '')) & 1023)) as key from (select case when t.to_kind in ('artifact', 'document') then t.to_id end as value) named where not exists (select from public.artifacts held where held.ref_key = named.value) union all select 1 as place, ((hashtext('artifacts') & -1024) | (hashtext(nullif(named.value, '')) & 1023)) as key from (select case when t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') then split_part(t.to_id, '#', 1) end as value) named where not exists (select from public.artifacts held where held.ref_key = named.value) union all select 1 as place, ((hashtext('components') & -1024) | (hashtext(nullif(named.value, '')) & 1023)) as key from (select case when t.to_kind = 'component' then t.to_id end as value) named where not exists (select from public.components held where held.project_key || '/' || held.id = named.value)) looked where key is not null order by place, key) named;
end if;
t := new;
marked_nobody := coalesce((not (t.to_kind in ('artifact', 'ask', 'ask_block', 'block', 'check', 'comment', 'comment_block', 'component', 'constraint', 'handoff', 'interaction', 'issue', 'lens',
		'lens_block', 'lens_kind', 'message', 'message_block', 'page', 'person', 'priority', 'requirement', 'result', 'risk', 'role', 'session')) and (t.from_kind not in ('attribute', 'lens_kind', 'page', 'person', 'role', 'session', 'supertag') or t.from_kind = 'session' and octet_length(t.from_id) > 1024) and not (exists (select from public.issues p where t.from_kind = 'issue' and t.to_kind = 'priority' and p.key = t.from_id)) and not (exists (select from public.graph_nodes p where p.kind = t.from_kind and p.id = t.from_id))), false);
marked_every_project := coalesce((t.to_kind in ('artifact', 'ask', 'ask_block', 'block', 'check', 'comment', 'comment_block', 'component', 'constraint', 'handoff', 'interaction', 'issue', 'lens',
		'lens_block', 'lens_kind', 'message', 'message_block', 'page', 'person', 'priority', 'requirement', 'result', 'risk', 'role', 'session') and (t.from_kind not in ('attribute', 'lens_kind', 'page', 'person', 'role', 'session', 'supertag') or t.from_kind = 'session' and octet_length(t.from_id) > 1024) and not (exists (select from public.issues p where t.from_kind = 'issue' and t.to_kind = 'priority' and p.key = t.from_id)) and not (exists (select from public.graph_nodes p where p.kind = t.from_kind and p.id = t.from_id))), false);
if tg_op = 'UPDATE' and not was_unfilled then was_unfilled := ('!' = any(old.target_project_keys)) and not marked_nobody or ('*' = any(old.target_project_keys)) and not marked_every_project; end if;
t := new;
source_scalar_0 := (case when (t.from_kind = 'priority' or t.from_kind = 'issue' and t.to_kind = 'priority') then 'deployment' else (select case writer.who ->> 'kind' when 'session' then coalesce('session:' || nullif(writer.who ->> 'id', ''), 'person:' || nullif(writer.who ->> 'owner', ''), 'session:' || (writer.who ->> 'id')) when 'user' then 'person:' || (writer.who ->> 'id') else 'deployment' end from (select coalesce(t.who, (select caused.actor from events caused where caused.id = t.source_event), '{}') as who) writer) end)::text;
t := new;
if true then
if (t.to_kind = 'project') and (t.to_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_12_values, source_fact_36_exists;
end if;
end if;
if true then
if (t.asserted) and (t.to_kind = 'session') and (t.kind in ('answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by')) then
  with source_rows as materialized (select p.key from public.projects p where (coalesce(t.who, (select caused.actor from events caused where caused.id = t.source_event), '{}') ->> 'id' = t.to_id) and (p.key = coalesce(t.who, (select caused.actor from events caused where caused.id = t.source_event), '{}') ->> 'project') order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_1_present, source_fact_22_values, source_fact_40_exists;
end if;
end if;
if true then
if (t.from_kind = 'issue') and (t.to_kind = 'priority') and (t.from_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.from_id) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_62.present, false), source_home_62.project, source_home_62.owner, source_home_62.parties into source_2_present, source_fact_62_present, source_fact_62_project, source_fact_62_owner, source_fact_62_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_62 on true;
end if;
end if;
if true then
if (t.to_kind = 'issue') and (t.to_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_3_present, source_fact_0_values, source_fact_24_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind <> 'value') and (t.from_kind = 'session') and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.from_id) and (not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.from_id) and (not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_63.present, false), source_home_63.project, source_home_63.owner, source_home_63.parties into source_4_present, source_fact_63_present, source_fact_63_project, source_fact_63_owner, source_fact_63_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_63 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  end if;
  select true, array(select (p.project_key)::text), coalesce((p.project_key is null and p.owner is null), false), true, coalesce((p.project_key is null and p.owner is not null), false), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_5_present, source_fact_13_values, source_fact_37_exists, source_fact_50_exists, source_fact_51_required, source_fact_51_parties from public.agent_sessions p where (p.id = t.to_id);
  if not found then source_5_present := false; source_fact_13_values := '{}'::text[]; source_fact_37_exists := false; source_fact_50_exists := false; source_fact_51_required := false; source_fact_51_parties := '{}'::text[]; end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
  if strpos(t.to_id, '/') > 0 then
    perform 1 from public.artifacts p where (p.ref_key = t.to_id) order by p.id for key share;
  else
    perform 1 from public.artifacts p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  end if;
  if strpos(t.to_id, '/') > 0 then
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_6_present, source_fact_1_values, source_fact_25_exists, source_fact_44_required, source_fact_44_parties;
  else
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_6_present, source_fact_1_values, source_fact_25_exists, source_fact_44_required, source_fact_44_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_7_present, source_fact_2_values, source_fact_26_exists, source_fact_45_required, source_fact_45_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_8_present, source_fact_5_values, source_fact_29_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_9_present, source_fact_6_values, source_fact_30_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_10_present, source_fact_3_values, source_fact_15_values, source_fact_27_exists, source_fact_46_required, source_fact_46_parties, source_fact_53_required, source_fact_53_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_11_present, source_fact_4_values, source_fact_16_values, source_fact_28_exists, source_fact_47_required, source_fact_47_parties, source_fact_54_required, source_fact_54_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_12_present, source_fact_9_values, source_fact_19_values, source_fact_33_exists, source_fact_57_required, source_fact_57_parties;
end if;
end if;
if true then
if (t.to_kind = 'component') then
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_13_present, source_fact_10_values, source_fact_34_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_14_present, source_fact_11_values, source_fact_35_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_15_present, source_fact_7_values, source_fact_17_values, source_fact_31_exists, source_fact_48_required, source_fact_48_parties, source_fact_55_required, source_fact_55_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_16_present, source_fact_8_values, source_fact_18_values, source_fact_32_exists, source_fact_49_required, source_fact_49_parties, source_fact_56_required, source_fact_56_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind)) then
if ((t.to_kind <> 'value' or t.from_kind in ('attestation', 'attestation_run', 'milestone', 'plan', 'priority', 'pull_request_attestation', 'step'))) and (t.from_kind) is not null and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_61.present, false), source_home_61.project, source_home_61.owner, source_home_61.parties into source_17_present, source_fact_21_values, source_fact_39_exists, source_fact_59_required, source_fact_59_parties, source_fact_61_present, source_fact_61_project, source_fact_61_owner, source_fact_61_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.subject_parties)::text[] as parties from source_rows p order by project limit 1) source_home_61 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (not (t.to_kind <> 'value' or t.from_kind in ('attestation', 'attestation_run', 'milestone', 'plan', 'priority', 'pull_request_attestation', 'step'))) and (t.from_kind) is not null and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.subject_project is null and p.owner is null) or p.target_project_keys is null) or p.subject_project = '!'), coalesce(source_home_64.present, false), source_home_64.project, source_home_64.owner, source_home_64.parties into source_18_present, source_fact_42_exists, source_fact_64_present, source_fact_64_project, source_fact_64_owner, source_fact_64_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.subject_parties)::text[] as parties from source_rows p order by project limit 1) source_home_64 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind <> 'value') and (not (t.to_kind = 'person' and t.kind in ('alias_of', 'answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by'))) and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_19_present, source_fact_14_values, source_fact_20_values, source_fact_38_exists, source_fact_52_required, source_fact_52_parties, source_fact_58_required, source_fact_58_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.from_kind) is not null and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.subject_project is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_20_present, source_fact_43_exists, source_fact_65_values, source_fact_66_required, source_fact_66_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind)) then
if (t.from_kind = 'interaction') and (t.to_kind = 'value') and (t.from_kind) is not null and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_21_present, source_fact_23_values, source_fact_41_exists, source_fact_60_required, source_fact_60_parties;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_65_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_42_exists and not source_fact_43_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_66_parties as parties where source_fact_66_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_66_parties as parties where source_fact_66_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_66_parties as parties where source_fact_66_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_36_exists and not source_fact_37_exists and not source_fact_38_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_36_exists and not source_fact_37_exists and not source_fact_38_exists and not source_fact_39_exists and not source_fact_40_exists and not source_fact_41_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_42_exists and not source_fact_43_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project union all select '!'::text as project where (marked_nobody) union all select '*'::text as project where (marked_every_project) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project union all select '!'::text as project where (marked_nobody) union all select '*'::text as project where (marked_every_project) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project union all select '!'::text as project where (marked_nobody) union all select '*'::text as project where (marked_every_project) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_50_exists union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select source_fact_55_parties as parties where source_fact_55_required union all select source_fact_56_parties as parties where source_fact_56_required union all select source_fact_57_parties as parties where source_fact_57_required union all select source_fact_58_parties as parties where source_fact_58_required union all select source_fact_59_parties as parties where source_fact_59_required union all select source_fact_60_parties as parties where source_fact_60_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_50_exists union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select source_fact_55_parties as parties where source_fact_55_required union all select source_fact_56_parties as parties where source_fact_56_required union all select source_fact_57_parties as parties where source_fact_57_required union all select source_fact_58_parties as parties where source_fact_58_required union all select source_fact_59_parties as parties where source_fact_59_required union all select source_fact_60_parties as parties where source_fact_60_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_50_exists union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select source_fact_55_parties as parties where source_fact_55_required union all select source_fact_56_parties as parties where source_fact_56_required union all select source_fact_57_parties as parties where source_fact_57_required union all select source_fact_58_parties as parties where source_fact_58_required union all select source_fact_59_parties as parties where source_fact_59_required union all select source_fact_60_parties as parties where source_fact_60_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_61_project)::text as project, (source_fact_61_owner)::text as owner, (source_fact_61_parties)::text[] as parties where source_fact_61_present union all select 1 as place, (source_fact_62_project)::text as project, (source_fact_62_owner)::text as owner, (source_fact_62_parties)::text[] as parties where source_fact_62_present union all select 2 as place, (source_fact_63_project)::text as project, (source_fact_63_owner)::text as owner, (source_fact_63_parties)::text[] as parties where source_fact_63_present union all select 3 as place, (source_fact_64_project)::text as project, (source_fact_64_owner)::text as owner, (source_fact_64_parties)::text[] as parties where source_fact_64_present union all select 4 as place, (null::text)::text as project, (source_scalar_0)::text as owner, (array(select distinct person from unnest(array[(source_scalar_0)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_36_exists and not source_fact_37_exists and not source_fact_38_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_36_exists and not source_fact_37_exists and not source_fact_38_exists and not source_fact_39_exists and not source_fact_40_exists and not source_fact_41_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_42_exists and not source_fact_43_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project union all select '!'::text as project where (marked_nobody) union all select '*'::text as project where (marked_every_project) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_65_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project union all select '!'::text as project where (marked_nobody) union all select '*'::text as project where (marked_every_project) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_65_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project union all select '!'::text as project where (marked_nobody) union all select '*'::text as project where (marked_every_project) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_65_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_50_exists union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select source_fact_55_parties as parties where source_fact_55_required union all select source_fact_56_parties as parties where source_fact_56_required union all select source_fact_57_parties as parties where source_fact_57_required union all select source_fact_58_parties as parties where source_fact_58_required union all select source_fact_59_parties as parties where source_fact_59_required union all select source_fact_60_parties as parties where source_fact_60_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_66_parties as parties where source_fact_66_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_50_exists union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select source_fact_55_parties as parties where source_fact_55_required union all select source_fact_56_parties as parties where source_fact_56_required union all select source_fact_57_parties as parties where source_fact_57_required union all select source_fact_58_parties as parties where source_fact_58_required union all select source_fact_59_parties as parties where source_fact_59_required union all select source_fact_60_parties as parties where source_fact_60_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_66_parties as parties where source_fact_66_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_50_exists union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select source_fact_55_parties as parties where source_fact_55_required union all select source_fact_56_parties as parties where source_fact_56_required union all select source_fact_57_parties as parties where source_fact_57_required union all select source_fact_58_parties as parties where source_fact_58_required union all select source_fact_59_parties as parties where source_fact_59_required union all select source_fact_60_parties as parties where source_fact_60_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_66_parties as parties where source_fact_66_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_61_project)::text as project, (source_fact_61_owner)::text as owner, (source_fact_61_parties)::text[] as parties where source_fact_61_present union all select 1 as place, (source_fact_62_project)::text as project, (source_fact_62_owner)::text as owner, (source_fact_62_parties)::text[] as parties where source_fact_62_present union all select 2 as place, (source_fact_63_project)::text as project, (source_fact_63_owner)::text as owner, (source_fact_63_parties)::text[] as parties where source_fact_63_present union all select 3 as place, (source_fact_64_project)::text as project, (source_fact_64_owner)::text as owner, (source_fact_64_parties)::text[] as parties where source_fact_64_present union all select 4 as place, (null::text)::text as project, (source_scalar_0)::text as owner, (array(select distinct person from unnest(array[(source_scalar_0)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_36_exists and not source_fact_37_exists and not source_fact_38_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_36_exists and not source_fact_37_exists and not source_fact_38_exists and not source_fact_39_exists and not source_fact_40_exists and not source_fact_41_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_42_exists and not source_fact_43_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project union all select '!'::text as project where (marked_nobody) union all select '*'::text as project where (marked_every_project) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project union all select '!'::text as project where (marked_nobody) union all select '*'::text as project where (marked_every_project) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project union all select '!'::text as project where (marked_nobody) union all select '*'::text as project where (marked_every_project) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_50_exists union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select source_fact_55_parties as parties where source_fact_55_required union all select source_fact_56_parties as parties where source_fact_56_required union all select source_fact_57_parties as parties where source_fact_57_required union all select source_fact_58_parties as parties where source_fact_58_required union all select source_fact_59_parties as parties where source_fact_59_required union all select source_fact_60_parties as parties where source_fact_60_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_50_exists union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select source_fact_55_parties as parties where source_fact_55_required union all select source_fact_56_parties as parties where source_fact_56_required union all select source_fact_57_parties as parties where source_fact_57_required union all select source_fact_58_parties as parties where source_fact_58_required union all select source_fact_59_parties as parties where source_fact_59_required union all select source_fact_60_parties as parties where source_fact_60_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_50_exists union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select source_fact_55_parties as parties where source_fact_55_required union all select source_fact_56_parties as parties where source_fact_56_required union all select source_fact_57_parties as parties where source_fact_57_required union all select source_fact_58_parties as parties where source_fact_58_required union all select source_fact_59_parties as parties where source_fact_59_required union all select source_fact_60_parties as parties where source_fact_60_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_61_project)::text as project, (source_fact_61_owner)::text as owner, (source_fact_61_parties)::text[] as parties where source_fact_61_present union all select 1 as place, (source_fact_62_project)::text as project, (source_fact_62_owner)::text as owner, (source_fact_62_parties)::text[] as parties where source_fact_62_present union all select 2 as place, (source_fact_63_project)::text as project, (source_fact_63_owner)::text as owner, (source_fact_63_parties)::text[] as parties where source_fact_63_present union all select 3 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 4 as place, (null::text)::text as project, (source_scalar_0)::text as owner, (array(select distinct person from unnest(array[(source_scalar_0)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end;
end
$$;
revoke all on function public.graph_tuples_row_security_stamp() from public;
create or replace function public.issue_resolved_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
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
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.issue_key is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.issue_resolved_row_security_stamp() from public;
create or replace function public.merge_window_stack_lending_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.merge_window_stack_lending%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_8_exists boolean := false;
source_fact_10_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_16_exists boolean := false;
source_2_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_11_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_17_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
if tg_op = 'UPDATE' and ((old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null) and current_setting('dispatch.key_fill', true) is distinct from 'merge_window_stack_lending' and not exists (select from public.key_fills fill where fill.table_name = 'merge_window_stack_lending' and fill.started_at is not null) then
  new.target_project_keys := old.target_project_keys;
  new.target_owner_required := old.target_owner_required;
  new.target_parties := old.target_parties;
  new.source_rule_required := old.source_rule_required;
  new.words_unread := old.words_unread;
  return new;
end if;
t := new;
if was_unfilled or tg_op = 'INSERT' or (new.lender_pr is distinct from old.lender_pr or new.lower_pr is distinct from old.lower_pr or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, ((hashtext('pull_request_items') & -1024) | (hashtext(nullif(regexp_replace(lower(t.repo), '\.git$', '') || '#' || named.number, '')) & 1023)) as key from (select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end as number from jsonb_array_elements(jsonb_build_array(t.lower_pr, t.lender_pr)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = regexp_replace(lower(t.repo), '\.git$', '') and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if true then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key in (t.lower_issue, t.lender_issue)) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_0_values, source_fact_3_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.lower_pr is distinct from old.lower_pr or new.repo is distinct from old.repo)) then
if (t.lower_pr) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.lower_pr is distinct from old.lower_pr or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.lower_pr) and (p.repo = regexp_replace(lower(t.repo), '\.git$', '')) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.lower_pr) and (p.repo = regexp_replace(lower(t.repo), '\.git$', '')) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.words_unread), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_4_exists, source_fact_6_required, source_fact_6_parties, source_fact_8_exists, source_fact_10_exists, source_fact_12_exists, source_fact_14_exists, source_fact_16_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.lender_pr is distinct from old.lender_pr or new.repo is distinct from old.repo)) then
if (t.lender_pr) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.lender_pr is distinct from old.lender_pr or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.lender_pr) and (p.repo = regexp_replace(lower(t.repo), '\.git$', '')) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.lender_pr) and (p.repo = regexp_replace(lower(t.repo), '\.git$', '')) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.words_unread), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_2_values, source_fact_5_exists, source_fact_7_required, source_fact_7_parties, source_fact_9_exists, source_fact_11_exists, source_fact_13_exists, source_fact_15_exists, source_fact_17_exists;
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_14_exists or source_fact_15_exists) then null::boolean else not (source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists) or (source_fact_8_exists or source_fact_9_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.lower_pr, t.lender_pr)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = regexp_replace(lower(t.repo), '\.git$', '') and item.number = case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end)) end as key_source_rule_required, case when (source_fact_16_exists or source_fact_17_exists) then null::boolean else (source_fact_8_exists or source_fact_9_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.lower_pr, t.lender_pr)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = regexp_replace(lower(t.repo), '\.git$', '') and item.number = case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.merge_window_stack_lending_row_security_stamp() from public;
create or replace function public.message_block_refs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.message_block_refs%rowtype;
begin
<<plain>>
declare
  own_project text;
  target_project text;
  source_project text;
  source_plain boolean;
begin
  exit plain when tg_op <> 'INSERT' or new.copied_project_keys is not null or new.copied_owner_required is not null or new.copied_parties is not null;
  t := new;
  exit plain when ((t.to_kind = 'session') and (t.to_id is not null)) or (('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (t.to_id is not null));
  if ((t.to_kind = 'project')) then
  select p.key, p.key <> '' into source_project, source_plain from public.projects p where (p.key = t.to_id);
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'issue')) then
  select p.project_key, p.project_key <> '' into source_project, source_plain from public.issues p where (p.key = t.to_id);
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'session')) then
  perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  select p.project_key, p.project_key <> '' and p.owner is null into source_project, source_plain from public.agent_sessions p where (p.id = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'message_block_refs' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind in ('artifact', 'document'))) then
  if strpos(t.to_id, '/') > 0 then
  perform 1 from public.artifacts p where (p.ref_key = t.to_id) order by p.id for key share;
  else
  perform 1 from public.artifacts p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  if strpos(t.to_id, '/') > 0 then
  select p.subject_project, p.subject_project <> '' and count(*) over () = 1 and p.owner is null into source_project, source_plain from public.artifacts p where (p.ref_key = t.to_id);
  else
  select p.subject_project, p.subject_project <> '' and count(*) over () = 1 and p.owner is null into source_project, source_plain from public.artifacts p where (p.id::text = t.to_id);
  end if;
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'message_block_refs' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block'))) then
  perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  select p.subject_project, p.subject_project <> '' and count(*) over () = 1 and p.owner is null into source_project, source_plain from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'message_block_refs' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'ask')) then
  perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 into source_project, source_plain from public.asks p where (p.id::text = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'message_block_refs' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%')) then
  perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 into source_project, source_plain from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'message_block_refs' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'comment')) then
  perform 1 from public.comments p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.comments p where (p.id::text = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'message_block_refs' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%')) then
  perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'message_block_refs' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'result')) then
  perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.check_results p where (p.id::text = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'message_block_refs' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'component')) then
  select p.project_key, p.project_key <> '' and count(*) over () = 1 into source_project, source_plain from public.components p where (p.project_key || '/' || p.id = t.to_id);
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'handoff')) then
  perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  select p.project_key, p.project_key <> '' into source_project, source_plain from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'message_block_refs' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  perform 1 from public.messages p where (p.id = t.message_id) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.messages p where (p.id = t.message_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'message_block_refs' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  if ((t.to_kind = 'message')) then
  perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.messages p where (p.id::text = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'message_block_refs' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%')) then
  perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'message_block_refs' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  select p.subject_project, p.subject_project <> '' and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required and p.state <> 'gone' and p.visibility = 'project' into source_project, source_plain from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'message_block_refs' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  if found or (((t.to_kind in ('artifact', 'document')))) is not true then
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  exit plain when own_project is null;
  new.project_key := own_project;
  new.owner := null;
  new.parties := null;
  new.target_project_keys := case when target_project is null then '{}'::text[] else array[target_project] end;
  new.target_owner_required := false;
  new.target_parties := '{}'::text[];
  new.copied_project_keys := '{}'::text[];
  new.copied_owner_required := false;
  new.copied_parties := '{}'::text[];
  return new;
end plain;
declare
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_34_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_2_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_35_exists boolean := false;
source_fact_44_exists boolean := false;
source_fact_45_required boolean := false; source_fact_45_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_38_required boolean := false; source_fact_38_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_6_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_7_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_15_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];
source_fact_47_required boolean := false; source_fact_47_parties text[] := '{}'::text[];
source_8_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_16_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_fact_41_required boolean := false; source_fact_41_parties text[] := '{}'::text[];
source_fact_48_required boolean := false; source_fact_48_parties text[] := '{}'::text[];
source_9_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_19_values text[] := '{}'::text[];
source_fact_31_exists boolean := false;
source_fact_51_required boolean := false; source_fact_51_parties text[] := '{}'::text[];
source_10_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_32_exists boolean := false;
source_11_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_33_exists boolean := false;
source_12_present boolean := false;
source_fact_21_values text[] := '{}'::text[];
source_fact_37_exists boolean := false;
source_fact_53_required boolean := false; source_fact_53_parties text[] := '{}'::text[];
source_fact_54_present boolean := false; source_fact_54_project text; source_fact_54_owner text; source_fact_54_parties text[];
source_13_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_17_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_42_required boolean := false; source_fact_42_parties text[] := '{}'::text[];
source_fact_49_required boolean := false; source_fact_49_parties text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_18_values text[] := '{}'::text[];
source_fact_30_exists boolean := false;
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];
source_fact_50_required boolean := false; source_fact_50_parties text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_20_values text[] := '{}'::text[];
source_fact_36_exists boolean := false;
source_fact_46_required boolean := false; source_fact_46_parties text[] := '{}'::text[];
source_fact_52_required boolean := false; source_fact_52_parties text[] := '{}'::text[];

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
if was_unfilled or tg_op = 'INSERT' or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 1 as place, ((hashtext('issues') & -1024) | (hashtext(nullif(named.value, '')) & 1023)) as key from (select case when t.to_kind = 'issue' then t.to_id end as value) named where not exists (select from public.issues held where held.key = named.value) union all select 1 as place, ((hashtext('artifacts') & -1024) | (hashtext(nullif(named.value, '')) & 1023)) as key from (select case when t.to_kind in ('artifact', 'document') then t.to_id end as value) named where not exists (select from public.artifacts held where held.ref_key = named.value) union all select 1 as place, ((hashtext('artifacts') & -1024) | (hashtext(nullif(named.value, '')) & 1023)) as key from (select case when t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') then split_part(t.to_id, '#', 1) end as value) named where not exists (select from public.artifacts held where held.ref_key = named.value) union all select 1 as place, ((hashtext('components') & -1024) | (hashtext(nullif(named.value, '')) & 1023)) as key from (select case when t.to_kind = 'component' then t.to_id end as value) named where not exists (select from public.components held where held.project_key || '/' || held.id = named.value)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if true then
if (t.to_kind = 'project') and (t.to_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_12_values, source_fact_34_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') and (t.to_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  end if;
  select true, array(select (p.project_key)::text), coalesce((p.project_key is null and p.owner is null), false), true, coalesce((p.project_key is null and p.owner is not null), false), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_13_values, source_fact_35_exists, source_fact_44_exists, source_fact_45_required, source_fact_45_parties from public.agent_sessions p where (p.id = t.to_id);
  if not found then source_2_present := false; source_fact_13_values := '{}'::text[]; source_fact_35_exists := false; source_fact_44_exists := false; source_fact_45_required := false; source_fact_45_parties := '{}'::text[]; end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
  if strpos(t.to_id, '/') > 0 then
    perform 1 from public.artifacts p where (p.ref_key = t.to_id) order by p.id for key share;
  else
    perform 1 from public.artifacts p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  end if;
  if strpos(t.to_id, '/') > 0 then
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_values, source_fact_23_exists, source_fact_38_required, source_fact_38_parties;
  else
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_values, source_fact_23_exists, source_fact_38_required, source_fact_38_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_2_values, source_fact_24_exists, source_fact_39_required, source_fact_39_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_5_present, source_fact_5_values, source_fact_27_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_6_present, source_fact_6_values, source_fact_28_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_7_present, source_fact_3_values, source_fact_15_values, source_fact_25_exists, source_fact_40_required, source_fact_40_parties, source_fact_47_required, source_fact_47_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_8_present, source_fact_4_values, source_fact_16_values, source_fact_26_exists, source_fact_41_required, source_fact_41_parties, source_fact_48_required, source_fact_48_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_9_present, source_fact_9_values, source_fact_19_values, source_fact_31_exists, source_fact_51_required, source_fact_51_parties;
end if;
end if;
if true then
if (t.to_kind = 'component') then
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_10_present, source_fact_10_values, source_fact_32_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_11_values, source_fact_33_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id)) then
if (t.message_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) then
    perform 1 from public.messages p where (p.id = t.message_id) order by p.created_at, p.id for key share;
  end if;
  select true, array(select (unnest(p.target_project_keys))::text), coalesce(((p.project_key is null and p.owner is null) or p.target_project_keys is null), false), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[] into source_12_present, source_fact_21_values, source_fact_37_exists, source_fact_53_required, source_fact_53_parties, source_fact_54_present, source_fact_54_project, source_fact_54_owner, source_fact_54_parties from public.messages p where (p.id = t.message_id);
  if not found then source_12_present := false; source_fact_21_values := '{}'::text[]; source_fact_37_exists := false; source_fact_53_required := false; source_fact_53_parties := '{}'::text[]; source_fact_54_present := false; end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_7_values, source_fact_17_values, source_fact_29_exists, source_fact_42_required, source_fact_42_parties, source_fact_49_required, source_fact_49_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_14_present, source_fact_8_values, source_fact_18_values, source_fact_30_exists, source_fact_43_required, source_fact_43_parties, source_fact_50_required, source_fact_50_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_15_present, source_fact_14_values, source_fact_20_values, source_fact_36_exists, source_fact_46_required, source_fact_46_parties, source_fact_52_required, source_fact_52_parties;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_36_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_36_exists and not source_fact_37_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select '!'::text as project where (t.message_id is not null) and not source_12_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select '!'::text as project where (t.message_id is not null) and not source_12_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select '!'::text as project where (t.message_id is not null) and not source_12_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_54_project)::text as project, (source_fact_54_owner)::text as owner, (source_fact_54_parties)::text[] as parties where source_fact_54_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.message_id is not null) and not source_12_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end;
end
$$;
revoke all on function public.message_block_refs_row_security_stamp() from public;
create or replace function public.priority_members_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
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
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.issue_key is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.priority_members_row_security_stamp() from public;
create or replace function public.priority_nodes_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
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
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.priority_tuples%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
marked_nobody boolean := false;
marked_every_project boolean := false;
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
marked_nobody := coalesce((not (t.to_kind in ('issue', 'priority')) and not (exists (select from public.issues p where t.from_kind = 'issue' and p.key = t.from_id) or exists (select from public.priority_nodes p where p.kind = t.from_kind and p.id = t.from_id))), false);
marked_every_project := coalesce((t.to_kind in ('issue', 'priority') and not (exists (select from public.issues p where t.from_kind = 'issue' and p.key = t.from_id) or exists (select from public.priority_nodes p where p.kind = t.from_kind and p.id = t.from_id))), false);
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (marked_nobody) union all select '*'::text as project where (marked_every_project) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (marked_nobody) union all select '*'::text as project where (marked_every_project) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (marked_nobody) union all select '*'::text as project where (marked_every_project) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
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
create or replace function public.pull_request_heads_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.pull_request_heads%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
marked_every_project boolean := false;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;

begin
if tg_op = 'INSERT' and current_setting('transaction_isolation') = 'read committed' then
  perform 1 from public.pull_request_heads held where held.repo = new.repo and held.number = new.number for key share;
  if found then
    select held.target_project_keys, held.target_owner_required, held.target_parties, held.source_rule_required, held.words_unread, held.copied_project_keys, held.copied_owner_required, held.copied_parties into new.target_project_keys, new.target_owner_required, new.target_parties, new.source_rule_required, new.words_unread, new.copied_project_keys, new.copied_owner_required, new.copied_parties from public.pull_request_heads held where held.repo = new.repo and held.number = new.number and not ((held.target_project_keys is null) or held.source_rule_required is null or held.words_unread is null)
      and array_position(held.target_project_keys, null) is null and array_position(held.copied_project_keys, null) is null;
    if found then return new; end if;
  end if;
end if;
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
marked_every_project := coalesce((t.item_claims_unread is not false), false);
t := new;
t := new;
if true then
if (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_0_values, source_fact_2_exists;
end if;
end if;
if true then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = any(coalesce(t.item_claim_issue_keys, '{}'::text[]))) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_1_values, source_fact_3_exists;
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
select * into k from (select case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, not (t.item_own_claimed and not t.item_words_unread) as key_source_rule_required, t.item_words_unread as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.pull_request_heads_row_security_stamp() from public;
create or replace function public.pull_request_items_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.pull_request_items%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
marked_every_project boolean := false;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
marked_every_project := coalesce((t.item_claims_unread is not false), false);
t := new;
t := new;
if true then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = any(coalesce(t.item_claim_issue_keys, '{}'::text[]))) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_0_values, source_fact_1_exists;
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
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '*'::text as project where (marked_every_project) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '*'::text as project where (marked_every_project) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, not (t.item_own_claimed and not t.item_words_unread) as key_source_rule_required, t.item_words_unread as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.pull_request_items_row_security_stamp() from public;
create or replace function public.workflow_nodes_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.workflow_nodes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
  awaited boolean := false;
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
  select * into recorded_writer from public.dispatch_writer_keys((t.made_by)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.made_by ->> 'kind' when 'session' then coalesce('session:' || nullif(t.made_by ->> 'id', ''), 'person:' || nullif(t.made_by ->> 'owner', ''), 'session:' || (t.made_by ->> 'id')) when 'user' then 'person:' || (t.made_by ->> 'id') else 'deployment' end)::text, (null::text)::text, t.writer_origin);
  awaited := recorded_writer.awaited;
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
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties, (case when source_fact_0_project is null and source_fact_0_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_0_project is null and source_fact_0_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_0_present union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 2 as place, (null::text)::text as project, (case t.made_by ->> 'kind' when 'session' then coalesce('session:' || nullif(t.made_by ->> 'id', ''), 'person:' || nullif(t.made_by ->> 'owner', ''), 'session:' || (t.made_by ->> 'id')) when 'user' then 'person:' || (t.made_by ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.made_by ->> 'kind' when 'session' then coalesce('session:' || nullif(t.made_by ->> 'id', ''), 'person:' || nullif(t.made_by ->> 'owner', ''), 'session:' || (t.made_by ->> 'id')) when 'user' then 'person:' || (t.made_by ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties, (case when source_fact_0_project is null and source_fact_0_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_0_project is null and source_fact_0_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_0_present union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (null::text)::text as project, (case t.made_by ->> 'kind' when 'session' then coalesce('session:' || nullif(t.made_by ->> 'id', ''), 'person:' || nullif(t.made_by ->> 'owner', ''), 'session:' || (t.made_by ->> 'id')) when 'user' then 'person:' || (t.made_by ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.made_by ->> 'kind' when 'session' then coalesce('session:' || nullif(t.made_by ->> 'id', ''), 'person:' || nullif(t.made_by ->> 'owner', ''), 'session:' || (t.made_by ->> 'id')) when 'user' then 'person:' || (t.made_by ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
if awaited and (new.project_key is null or new.writer_decides) and current_setting('dispatch.key_fill', true) is distinct from 'workflow_nodes' then
  if not exists (select from public.key_fills fill where fill.table_name = 'workflow_nodes' and fill.started_at is not null) then
    new.project_key := null;
    new.writer_decides := null;
    new.owner := null;
    new.parties := null;
    if (case t.made_by ->> 'kind' when 'session' then coalesce('session:' || nullif(t.made_by ->> 'id', ''), 'person:' || nullif(t.made_by ->> 'owner', ''), 'session:' || (t.made_by ->> 'id')) when 'user' then 'person:' || (t.made_by ->> 'id') else 'deployment' end)::text like 'session:_%' then new.writer_origin := 'conversation'; end if;
  end if;
end if;
return new;
end
$$;
revoke all on function public.workflow_nodes_row_security_stamp() from public;
create or replace function public.workflow_tuples_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.workflow_tuples%rowtype;
begin
<<plain>>
declare
  own_project text;
  target_project text;
  source_project text;
  source_plain boolean;
begin
  exit plain when tg_op <> 'INSERT' or new.copied_project_keys is not null or new.copied_owner_required is not null or new.copied_parties is not null;
  t := new;
  exit plain when ((t.to_kind = 'session') and (t.to_id is not null)) or (('session' = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (t.to_id is not null));
  if ((t.to_kind = 'project')) then
  select p.key, p.key <> '' into source_project, source_plain from public.projects p where (p.key = t.to_id);
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'issue')) then
  select p.project_key, p.project_key <> '' into source_project, source_plain from public.issues p where (p.key = t.to_id);
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'session')) then
  perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  select p.project_key, p.project_key <> '' and p.owner is null into source_project, source_plain from public.agent_sessions p where (p.id = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'workflow_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind in ('artifact', 'document'))) then
  if strpos(t.to_id, '/') > 0 then
  perform 1 from public.artifacts p where (p.ref_key = t.to_id) order by p.id for key share;
  else
  perform 1 from public.artifacts p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  if strpos(t.to_id, '/') > 0 then
  select p.subject_project, p.subject_project <> '' and count(*) over () = 1 and p.owner is null into source_project, source_plain from public.artifacts p where (p.ref_key = t.to_id);
  else
  select p.subject_project, p.subject_project <> '' and count(*) over () = 1 and p.owner is null into source_project, source_plain from public.artifacts p where (p.id::text = t.to_id);
  end if;
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'workflow_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block'))) then
  perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  select p.subject_project, p.subject_project <> '' and count(*) over () = 1 and p.owner is null into source_project, source_plain from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'workflow_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'ask')) then
  perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 into source_project, source_plain from public.asks p where (p.id::text = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'workflow_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%')) then
  perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 into source_project, source_plain from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'workflow_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'comment')) then
  perform 1 from public.comments p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.comments p where (p.id::text = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'workflow_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%')) then
  perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'workflow_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'result')) then
  perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.check_results p where (p.id::text = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'workflow_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'component')) then
  select p.project_key, p.project_key <> '' and count(*) over () = 1 into source_project, source_plain from public.components p where (p.project_key || '/' || p.id = t.to_id);
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'handoff')) then
  perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  select p.project_key, p.project_key <> '' into source_project, source_plain from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'workflow_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind = 'message')) then
  perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.messages p where (p.id::text = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'workflow_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  if ((t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%')) then
  perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'workflow_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  perform 1 from public.workflow_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id for key share;
  select p.project_key, p.project_key <> '' and p.owner is null and p.state <> 'gone' and p.visibility = 'project' into source_project, source_plain from public.workflow_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'workflow_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  perform 1 from public.workflow_nodes p where (p.kind = t.to_kind) and (p.id = t.to_id) order by p.kind, p.id for key share;
  select p.project_key, p.project_key <> '' and p.owner is null and p.state <> 'gone' and p.visibility = 'project' into source_project, source_plain from public.workflow_nodes p where (p.kind = t.to_kind) and (p.id = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'workflow_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  select p.subject_project, p.subject_project <> '' and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required and p.state <> 'gone' and p.visibility = 'project' into source_project, source_plain from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id);
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'workflow_tuples' and fill.started_at is not null) then
      new.project_key := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  if found or (((t.to_kind in ('artifact', 'document')))) is not true then
  exit plain when source_plain is not true or source_project <> coalesce(target_project, source_project);
  target_project := source_project;
  end if;
  exit plain when own_project is null;
  new.project_key := own_project;
  new.owner := null;
  new.parties := null;
  new.target_project_keys := case when target_project is null then '{}'::text[] else array[target_project] end;
  new.target_owner_required := false;
  new.target_parties := '{}'::text[];
  new.copied_project_keys := '{}'::text[];
  new.copied_owner_required := false;
  new.copied_parties := '{}'::text[];
  return new;
end plain;
declare
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_35_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_2_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_36_exists boolean := false;
source_fact_45_exists boolean := false;
source_fact_46_required boolean := false; source_fact_46_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_6_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_30_exists boolean := false;
source_7_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_16_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_fact_41_required boolean := false; source_fact_41_parties text[] := '{}'::text[];
source_fact_48_required boolean := false; source_fact_48_parties text[] := '{}'::text[];
source_8_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_17_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_fact_42_required boolean := false; source_fact_42_parties text[] := '{}'::text[];
source_fact_49_required boolean := false; source_fact_49_parties text[] := '{}'::text[];
source_9_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_20_values text[] := '{}'::text[];
source_fact_33_exists boolean := false;
source_fact_52_required boolean := false; source_fact_52_parties text[] := '{}'::text[];
source_10_present boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_34_exists boolean := false;
source_11_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_12_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_18_values text[] := '{}'::text[];
source_fact_31_exists boolean := false;
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];
source_fact_50_required boolean := false; source_fact_50_parties text[] := '{}'::text[];
source_13_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_19_values text[] := '{}'::text[];
source_fact_32_exists boolean := false;
source_fact_44_required boolean := false; source_fact_44_parties text[] := '{}'::text[];
source_fact_51_required boolean := false; source_fact_51_parties text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_54_present boolean := false; source_fact_54_project text; source_fact_54_owner text; source_fact_54_parties text[];
source_15_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_38_required boolean := false; source_fact_38_parties text[] := '{}'::text[];
source_16_present boolean := false;
source_fact_15_values text[] := '{}'::text[];
source_fact_21_values text[] := '{}'::text[];
source_fact_37_exists boolean := false;
source_fact_47_required boolean := false; source_fact_47_parties text[] := '{}'::text[];
source_fact_53_required boolean := false; source_fact_53_parties text[] := '{}'::text[];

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
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_13_values, source_fact_35_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') and (t.to_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_2_values, source_fact_24_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.to_id) order by p.id for key share;
  end if;
  select true, array(select (p.project_key)::text), coalesce((p.project_key is null and p.owner is null), false), true, coalesce((p.project_key is null and p.owner is not null), false), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_14_values, source_fact_36_exists, source_fact_45_exists, source_fact_46_required, source_fact_46_parties from public.agent_sessions p where (p.id = t.to_id);
  if not found then source_2_present := false; source_fact_14_values := '{}'::text[]; source_fact_36_exists := false; source_fact_45_exists := false; source_fact_46_required := false; source_fact_46_parties := '{}'::text[]; end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
  if strpos(t.to_id, '/') > 0 then
    perform 1 from public.artifacts p where (p.ref_key = t.to_id) order by p.id for key share;
  else
    perform 1 from public.artifacts p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  end if;
  if strpos(t.to_id, '/') > 0 then
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_3_values, source_fact_25_exists, source_fact_39_required, source_fact_39_parties;
  else
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_3_values, source_fact_25_exists, source_fact_39_required, source_fact_39_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_4_values, source_fact_26_exists, source_fact_40_required, source_fact_40_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = t.to_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_5_present, source_fact_7_values, source_fact_29_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_6_present, source_fact_8_values, source_fact_30_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_7_present, source_fact_5_values, source_fact_16_values, source_fact_27_exists, source_fact_41_required, source_fact_41_parties, source_fact_48_required, source_fact_48_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_8_present, source_fact_6_values, source_fact_17_values, source_fact_28_exists, source_fact_42_required, source_fact_42_parties, source_fact_49_required, source_fact_49_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_9_present, source_fact_11_values, source_fact_20_values, source_fact_33_exists, source_fact_52_required, source_fact_52_parties;
end if;
end if;
if true then
if (t.to_kind = 'component') then
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_10_present, source_fact_12_values, source_fact_34_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) and (p.id = (case when (t.to_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.to_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_1_values, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_12_present, source_fact_9_values, source_fact_18_values, source_fact_31_exists, source_fact_43_required, source_fact_43_parties, source_fact_50_required, source_fact_50_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_10_values, source_fact_19_values, source_fact_32_exists, source_fact_44_required, source_fact_44_parties, source_fact_51_required, source_fact_51_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind) is not null and (t.from_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    perform 1 from public.workflow_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.workflow_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_54.present, false), source_home_54.project, source_home_54.owner, source_home_54.parties into source_14_present, source_fact_54_present, source_fact_54_project, source_fact_54_owner, source_fact_54_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_54 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind) is not null and (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.workflow_nodes p where (p.kind = t.to_kind) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.workflow_nodes p where (p.kind = t.to_kind) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_15_present, source_fact_0_values, source_fact_22_exists, source_fact_38_required, source_fact_38_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.subject_parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_16_present, source_fact_15_values, source_fact_21_values, source_fact_37_exists, source_fact_47_required, source_fact_47_parties, source_fact_53_required, source_fact_53_parties;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_23_exists and not source_fact_35_exists and not source_fact_36_exists and not source_fact_37_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_23_exists and not source_fact_35_exists and not source_fact_36_exists and not source_fact_37_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_45_exists union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_45_exists union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_45_exists union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_54_project)::text as project, (source_fact_54_owner)::text as owner, (source_fact_54_parties)::text[] as parties where source_fact_54_present union all select 1 as place, (null::text)::text as project, (case t.who ->> 'kind' when 'session' then coalesce('session:' || nullif(t.who ->> 'id', ''), 'person:' || nullif(t.who ->> 'owner', ''), 'session:' || (t.who ->> 'id')) when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.who ->> 'kind' when 'session' then coalesce('session:' || nullif(t.who ->> 'id', ''), 'person:' || nullif(t.who ->> 'owner', ''), 'session:' || (t.who ->> 'id')) when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end;
end
$$;
revoke all on function public.workflow_tuples_row_security_stamp() from public;
create or replace function public.graph_nodes_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[]; passed bigint;
begin
if tg_op = 'INSERT' then
if new.kind = 'lens_kind' then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and p.kind = 'lens_kind';
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_message_block_refs', (coalesce(nullif(current_setting('dispatch.keys_passed_message_block_refs', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if new.kind = 'lens_kind' then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and t.to_kind <> 'value' and not (t.to_kind = 'person' and t.kind in ('alias_of', 'answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by')) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and p.kind = 'lens_kind';
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_graph_tuples', (coalesce(nullif(current_setting('dispatch.keys_passed_graph_tuples', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
else
  if not (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.subject_parties is distinct from old.subject_parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.kind is distinct from old.kind) then return null; end if;
  if (old.subject_project is null and old.owner is null and (new.subject_project is not null or new.owner is not null)) or (old.target_project_keys is null and new.target_project_keys is not null and new.subject_project is not distinct from old.subject_project and new.owner is not distinct from old.owner and new.subject_parties is not distinct from old.subject_parties and new.id is not distinct from old.id and new.kind is not distinct from old.kind) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
    if not (started && array['message_block_refs', 'workflow_tuples', 'graph_tuples', 'write_suggestions']) then return null; end if;
  end if;
  perform 1 from public.graph_nodes held where held.ctid = new.ctid for update;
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
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_message_block_refs', (coalesce(nullif(current_setting('dispatch.keys_passed_message_block_refs', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_message_block_refs', (coalesce(nullif(current_setting('dispatch.keys_passed_message_block_refs', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_workflow_tuples', (coalesce(nullif(current_setting('dispatch.keys_passed_workflow_tuples', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_workflow_tuples', (coalesce(nullif(current_setting('dispatch.keys_passed_workflow_tuples', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (((t.to_kind <> 'value' or t.from_kind in ('attestation', 'attestation_run', 'milestone', 'plan', 'priority', 'pull_request_attestation', 'step')) and p.kind = t.from_kind and p.id = t.from_id) or (t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and t.to_kind <> 'value' and not (t.to_kind = 'person' and t.kind in ('alias_of', 'answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by')) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id) or (t.from_kind = 'interaction' and t.to_kind = 'value' and p.kind = t.from_kind and p.id = t.from_id)) and not (p.kind = 'session' and exists (select from public.agent_sessions session_row where session_row.id = p.id));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_graph_tuples', (coalesce(nullif(current_setting('dispatch.keys_passed_graph_tuples', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where (((t.to_kind <> 'value' or t.from_kind in ('attestation', 'attestation_run', 'milestone', 'plan', 'priority', 'pull_request_attestation', 'step')) and p.kind = t.from_kind and p.id = t.from_id) or (t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and t.to_kind <> 'value' and not (t.to_kind = 'person' and t.kind in ('alias_of', 'answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by')) and p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id) or (t.from_kind = 'interaction' and t.to_kind = 'value' and p.kind = t.from_kind and p.id = t.from_id)) and not (p.kind = 'session' and exists (select from public.agent_sessions session_row where session_row.id = p.id));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_graph_tuples', (coalesce(nullif(current_setting('dispatch.keys_passed_graph_tuples', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind <> 'value' and t.suggested_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end and p.id = t.suggested_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_write_suggestions', (coalesce(nullif(current_setting('dispatch.keys_passed_write_suggestions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind <> 'value' and t.suggested_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end) and p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end and p.id = t.suggested_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_write_suggestions', (coalesce(nullif(current_setting('dispatch.keys_passed_write_suggestions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
return null;
end
$$;
revoke all on function public.graph_nodes_row_security_propagate() from public;
create or replace function public.issues_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare passed bigint;
begin
if tg_op = 'INSERT' then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_message_block_refs', (coalesce(nullif(current_setting('dispatch.keys_passed_message_block_refs', true), ''), '0')::bigint + passed)::text, true);
end if;
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'issue' and p.key = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'issue' and p.key = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_graph_nodes', (coalesce(nullif(current_setting('dispatch.keys_passed_graph_nodes', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_graph_tuples', (coalesce(nullif(current_setting('dispatch.keys_passed_graph_tuples', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.issue_facts t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_issue_facts', (coalesce(nullif(current_setting('dispatch.keys_passed_issue_facts', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.issue_filings t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_issue_filings', (coalesce(nullif(current_setting('dispatch.keys_passed_issue_filings', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.issue_sessions t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_issue_sessions', (coalesce(nullif(current_setting('dispatch.keys_passed_issue_sessions', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.issue_task_progress_rules t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_issue_task_progress_rules', (coalesce(nullif(current_setting('dispatch.keys_passed_issue_task_progress_rules', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.question_owner_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_question_owner_revisions', (coalesce(nullif(current_setting('dispatch.keys_passed_question_owner_revisions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
return null;
end
$$;
revoke all on function public.issues_row_security_propagate() from public;
create or replace function public.priority_nodes_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[]; passed bigint;
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.kind is distinct from old.kind) then return null; end if;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
    if not (started && array['priority_tuples']) then return null; end if;
  end if;
  perform 1 from public.priority_nodes held where held.ctid = new.ctid for update;
if (started is null or 'priority_tuples' = any(started)) then
update public.priority_tuples t set "project_key" = t."project_key" from (select (new).*) p where ((t.to_kind <> 'value' or t.to_kind = 'value') and p.kind = t.from_kind and p.id = t.from_id) or (t.to_kind <> 'value' and p.kind = t.to_kind and p.id = t.to_id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_priority_tuples', (coalesce(nullif(current_setting('dispatch.keys_passed_priority_tuples', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'priority_tuples' = any(started)) then
update public.priority_tuples t set "project_key" = t."project_key" from (select (old).*) p where ((t.to_kind <> 'value' or t.to_kind = 'value') and p.kind = t.from_kind and p.id = t.from_id) or (t.to_kind <> 'value' and p.kind = t.to_kind and p.id = t.to_id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_priority_tuples', (coalesce(nullif(current_setting('dispatch.keys_passed_priority_tuples', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
return null;
end
$$;
revoke all on function public.priority_nodes_row_security_propagate() from public;
create or replace function public.projects_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare passed bigint;
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where (p.key = t.project_key) or (strpos(upper(t.id collate "C"), p.key) > 0 and t.kind = 'role' and p.key = substring(t.id from '^([A-Z][A-Z0-9]{1,9})\.[^.]+$')) or (strpos(upper(t.id collate "C"), p.key) > 0 and t.kind = 'role' and p.key = translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-([a-z][a-z0-9]{1,9})-.'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')) or (strpos(upper(t.id collate "C"), p.key) > 0 and t.kind = 'role' and p.key = translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-[a-z0-9]+-([a-z][a-z0-9]{1,9})-[0-9]+-(?!controller$)[a-z][a-z0-9-]{0,31}$'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')) or (strpos(upper(t.id collate "C"), p.key) > 0 and t.kind = 'role' and p.key in (substring(t.id from '^([A-Z][A-Z0-9]{1,9})\.[^.]+$'), translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-([a-z][a-z0-9]{1,9})-.'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ'), translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-[a-z0-9]+-([a-z][a-z0-9]{1,9})-[0-9]+-(?!controller$)[a-z][a-z0-9-]{0,31}$'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ'))) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (p.key = t.project_key) or (strpos(upper(t.id collate "C"), p.key) > 0 and t.kind = 'role' and p.key = substring(t.id from '^([A-Z][A-Z0-9]{1,9})\.[^.]+$')) or (strpos(upper(t.id collate "C"), p.key) > 0 and t.kind = 'role' and p.key = translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-([a-z][a-z0-9]{1,9})-.'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')) or (strpos(upper(t.id collate "C"), p.key) > 0 and t.kind = 'role' and p.key = translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-[a-z0-9]+-([a-z][a-z0-9]{1,9})-[0-9]+-(?!controller$)[a-z][a-z0-9-]{0,31}$'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')) or (strpos(upper(t.id collate "C"), p.key) > 0 and t.kind = 'role' and p.key in (substring(t.id from '^([A-Z][A-Z0-9]{1,9})\.[^.]+$'), translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-([a-z][a-z0-9]{1,9})-.'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ'), translate(substring(regexp_replace(t.id, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-[a-z0-9]+-([a-z][a-z0-9]{1,9})-[0-9]+-(?!controller$)[a-z][a-z0-9-]{0,31}$'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_graph_nodes', (coalesce(nullif(current_setting('dispatch.keys_passed_graph_nodes', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
return null;
end
$$;
revoke all on function public.projects_row_security_propagate() from public;
create or replace function public.pull_request_items_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[]; passed bigint;
begin
if tg_op = 'INSERT' then
  started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null and not (fill.table_name = 'events' and fill.done_at is not null and not exists (select from public.key_fills own where own.table_name = 'events_source_rule' and own.started_at is not null)));
if tg_op = 'INSERT' then
  perform 1 from public.events t, (select (new).*) p where (((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number))))) and ('events' = any(started) or not (((t.subject_project is null and t.owner is null) or t.target_project_keys is null) or t.type in ('merge_window.stack_lending_changed', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and (t.source_rule_required is null or t.words_unread is null))) order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (new).*) p where (((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number))))) and ('events' = any(started) or not (((t.subject_project is null and t.owner is null) or t.target_project_keys is null) or t.type in ('merge_window.stack_lending_changed', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and (t.source_rule_required is null or t.words_unread is null)));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_events', (coalesce(nullif(current_setting('dispatch.keys_passed_events', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((p.number = t.lower_pr and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) or (p.number = t.lender_pr and p.repo = regexp_replace(lower(t.repo), '\.git$', ''))) and ('merge_window_stack_lending' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_window_stack_lending', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_window_stack_lending', true), ''), '0')::bigint + passed)::text, true);
end if;
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then return null; end if;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null and not (fill.table_name = 'events' and fill.done_at is not null and not exists (select from public.key_fills own where own.table_name = 'events_source_rule' and own.started_at is not null)));
    if not (started && array['events', 'merge_window_stack_lending']) then return null; end if;
  end if;
  perform 1 from public.pull_request_items held where held.ctid = new.ctid for update;
if (started is null or 'events' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.events t, (select (new).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number)))) order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (new).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number))));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_events', (coalesce(nullif(current_setting('dispatch.keys_passed_events', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'events' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.events t, (select (old).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number)))) order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (old).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number))));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_events', (coalesce(nullif(current_setting('dispatch.keys_passed_events', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'merge_window_stack_lending' = any(started)) then
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.lower_pr and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) or (p.number = t.lender_pr and p.repo = regexp_replace(lower(t.repo), '\.git$', ''));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_window_stack_lending', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_window_stack_lending', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_stack_lending' = any(started)) then
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (p.number = t.lower_pr and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) or (p.number = t.lender_pr and p.repo = regexp_replace(lower(t.repo), '\.git$', ''));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_window_stack_lending', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_window_stack_lending', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
return null;
end
$$;
revoke all on function public.pull_request_items_row_security_propagate() from public;
create or replace function public.workflow_nodes_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[]; passed bigint;
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.kind is distinct from old.kind) then return null; end if;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
    if not (started && array['workflow_tuples']) then return null; end if;
  end if;
  perform 1 from public.workflow_nodes held where held.ctid = new.ctid for update;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where ((t.to_kind <> 'value' or t.to_kind = 'value') and p.kind = t.from_kind and p.id = t.from_id) or (t.to_kind <> 'value' and p.kind = t.to_kind and p.id = t.to_id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_workflow_tuples', (coalesce(nullif(current_setting('dispatch.keys_passed_workflow_tuples', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where ((t.to_kind <> 'value' or t.to_kind = 'value') and p.kind = t.from_kind and p.id = t.from_id) or (t.to_kind <> 'value' and p.kind = t.to_kind and p.id = t.to_id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_workflow_tuples', (coalesce(nullif(current_setting('dispatch.keys_passed_workflow_tuples', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
return null;
end
$$;
revoke all on function public.workflow_nodes_row_security_propagate() from public;
create or replace function public.workflow_tuples_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[]; passed bigint;
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.workflow_nodes p, (select (new).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue' order by p.kind, p.id for update of p;
end if;
update public.workflow_nodes p set "project_key" = p."project_key" from (select (new).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue';
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_workflow_nodes', (coalesce(nullif(current_setting('dispatch.keys_passed_workflow_nodes', true), ''), '0')::bigint + passed)::text, true);
end if;
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.kind is distinct from old.kind or new.to_kind is distinct from old.to_kind) then return null; end if;
  if (old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null)) or (old.target_project_keys is null and new.target_project_keys is not null and new.project_key is not distinct from old.project_key and new.owner is not distinct from old.owner and new.parties is not distinct from old.parties and new.from_id is not distinct from old.from_id and new.from_kind is not distinct from old.from_kind and new.kind is not distinct from old.kind and new.to_kind is not distinct from old.to_kind) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
    if not (started && array['workflow_nodes']) then return null; end if;
  end if;
  perform 1 from public.workflow_tuples held where held.ctid = new.ctid for update;
if (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.kind is distinct from old.kind or new.to_kind is distinct from old.to_kind) and (started is null or 'workflow_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.kind is distinct from old.kind or new.to_kind is distinct from old.to_kind) then
  perform 1 from public.workflow_nodes p, (select (new).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue' order by p.kind, p.id for update of p;
end if;
update public.workflow_nodes p set "project_key" = p."project_key" from (select (new).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue';
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_workflow_nodes', (coalesce(nullif(current_setting('dispatch.keys_passed_workflow_nodes', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.kind is distinct from old.kind or new.to_kind is distinct from old.to_kind) and (started is null or 'workflow_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.kind is distinct from old.kind or new.to_kind is distinct from old.to_kind) then
  perform 1 from public.workflow_nodes p, (select (old).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue' order by p.kind, p.id for update of p;
end if;
update public.workflow_nodes p set "project_key" = p."project_key" from (select (old).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue';
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_workflow_nodes', (coalesce(nullif(current_setting('dispatch.keys_passed_workflow_nodes', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
return null;
end
$$;
revoke all on function public.workflow_tuples_row_security_propagate() from public;
