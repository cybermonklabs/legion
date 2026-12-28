-- Undelivered role notices retain every copied source's project and owner protection.
set local lock_timeout = '500ms';
create or replace function public.events_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare
  t public.events%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_7_exists boolean := false;
source_fact_22_present boolean := false; source_fact_22_project text; source_fact_22_owner text; source_fact_22_parties text[];
source_1_present boolean := false;
source_fact_5_exists boolean := false;
source_fact_20_present boolean := false; source_fact_20_project text; source_fact_20_owner text; source_fact_20_parties text[];
source_2_present boolean := false;
source_fact_6_exists boolean := false;
source_fact_21_present boolean := false; source_fact_21_project text; source_fact_21_owner text; source_fact_21_parties text[];
source_3_present boolean := false;
source_fact_8_exists boolean := false;
source_fact_23_present boolean := false; source_fact_23_project text; source_fact_23_owner text; source_fact_23_parties text[];
source_4_present boolean := false;
source_fact_11_exists boolean := false;
source_fact_27_values text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_16_required boolean := false; source_fact_16_parties text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_10_exists boolean := false;
source_fact_25_present boolean := false; source_fact_25_project text; source_fact_25_owner text; source_fact_25_parties text[];
source_7_present boolean := false;
source_fact_9_exists boolean := false;
source_fact_24_present boolean := false; source_fact_24_project text; source_fact_24_owner text; source_fact_24_parties text[];
source_8_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_17_present boolean := false; source_fact_17_project text; source_fact_17_owner text; source_fact_17_parties text[];
source_9_present boolean := false;
source_fact_3_exists boolean := false;
source_fact_18_present boolean := false; source_fact_18_project text; source_fact_18_owner text; source_fact_18_parties text[];
source_10_present boolean := false;
source_fact_4_exists boolean := false;
source_fact_19_present boolean := false; source_fact_19_project text; source_fact_19_owner text; source_fact_19_parties text[];
source_fact_26_values text[] := '{}'::text[];
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_11_present boolean := false;
source_fact_14_exists boolean := false;
source_fact_30_values text[] := '{}'::text[];
source_fact_31_values text[] := '{}'::text[];
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_12_present boolean := false;
source_fact_12_exists boolean := false;
source_fact_28_values text[] := '{}'::text[];
source_fact_33_required boolean := false; source_fact_33_parties text[] := '{}'::text[];
source_13_present boolean := false;
source_fact_13_exists boolean := false;
source_fact_29_values text[] := '{}'::text[];
source_fact_34_required boolean := false; source_fact_34_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.actor is distinct from old.actor or new.payload is distinct from old.payload or new.type is distinct from old.type or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id or new.project_key is distinct from old.project_key or new.writer_origin is distinct from old.writer_origin or new.writer_person is distinct from old.writer_person or new.writer_project is distinct from old.writer_project or new.writer_recorded is distinct from old.writer_recorded); copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) and (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) then
  perform 1 from public.agent_sessions named where named.id = (t.payload ->> 'session_id') for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext((t.payload ->> 'session_id')));
  end if;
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
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null then
if (t.project_key) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project_key) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_22.present, false), source_home_22.project, source_home_22.owner, source_home_22.parties into source_0_present, source_fact_7_exists, source_fact_22_present, source_fact_22_project, source_fact_22_owner, source_fact_22_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_22 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null then
if (t.type in ('child.added', 'child.status', 'child.removed')) and (t.payload ->> 'child_key') is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.payload ->> 'child_key') order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_20.present, false), source_home_20.project, source_home_20.owner, source_home_20.parties into source_1_present, source_fact_5_exists, source_fact_20_present, source_fact_20_project, source_fact_20_owner, source_fact_20_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_20 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null then
if (t.type in ('step.recorded', 'plan.recorded')) and (t.payload ->> 'issue') is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.payload ->> 'issue') order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_21.present, false), source_home_21.project, source_home_21.owner, source_home_21.parties into source_2_present, source_fact_6_exists, source_fact_21_present, source_fact_21_project, source_fact_21_owner, source_fact_21_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_21 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null then
if (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_23.present, false), source_home_23.project, source_home_23.owner, source_home_23.parties into source_3_present, source_fact_8_exists, source_fact_23_present, source_fact_23_project, source_fact_23_owner, source_fact_23_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_23 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null then
if (t.type in ('result.recorded', 'result.retracted')) and (t.payload ->> 'issue') is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.payload ->> 'issue') order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), array(select (p.project_key)::text from source_rows p) into source_4_present, source_fact_11_exists, source_fact_27_values;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'user_agent_state.updated') and ((t.payload ->> 'session_id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.agent_sessions p where (p.id = (t.payload ->> 'session_id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = (t.payload ->> 'session_id')) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_5_present, source_fact_0_values, source_fact_1_exists, source_fact_15_exists, source_fact_16_required, source_fact_16_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type = 'references.published') and (t.payload ->> 'artifact_id') is not null and (t.payload ->> 'version') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.artifact_versions p where (p.artifact_id::text = t.payload ->> 'artifact_id') and (p.artifact_id = (case when (t.payload ->> 'artifact_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'artifact_id')::uuid end)) and (p.number::text = t.payload ->> 'version') and (p.number = (case when (t.payload ->> 'version') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'version')::bigint end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.artifact_versions p where (p.artifact_id::text = t.payload ->> 'artifact_id') and (p.artifact_id = (case when (t.payload ->> 'artifact_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'artifact_id')::uuid end)) and (p.number::text = t.payload ->> 'version') and (p.number = (case when (t.payload ->> 'version') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'version')::bigint end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), coalesce(source_home_25.present, false), source_home_25.project, source_home_25.owner, source_home_25.parties into source_6_present, source_fact_10_exists, source_fact_25_present, source_fact_25_project, source_fact_25_owner, source_fact_25_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_25 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) and (p.session_id is null) and (p.project_key is not null) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) and (p.session_id is null) and (p.project_key is not null) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_24.present, false), source_home_24.project, source_home_24.owner, source_home_24.parties into source_7_present, source_fact_9_exists, source_fact_24_present, source_fact_24_project, source_fact_24_owner, source_fact_24_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_24 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type like 'ask.%') and (coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.asks p where (p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_17.present, false), source_home_17.project, source_home_17.owner, source_home_17.parties into source_8_present, source_fact_2_exists, source_fact_17_present, source_fact_17_project, source_fact_17_owner, source_fact_17_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_17 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type like 'comment.%') and (coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_18.present, false), source_home_18.project, source_home_18.owner, source_home_18.parties into source_9_present, source_fact_3_exists, source_fact_18_present, source_fact_18_project, source_fact_18_owner, source_fact_18_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_18 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type like 'message.%') and (coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.messages p where (p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), coalesce(source_home_19.present, false), source_home_19.project, source_home_19.owner, source_home_19.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_10_present, source_fact_4_exists, source_fact_19_present, source_fact_19_project, source_fact_19_owner, source_fact_19_parties, source_fact_26_values, source_fact_32_required, source_fact_32_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_19 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.events p where (p.id = case when t.type = 'role.undelivered' and t.payload ->> 'event_id' ~ '^[0-9]{1,18}$' then (t.payload ->> 'event_id')::bigint end) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.events p where (p.id = case when t.type = 'role.undelivered' and t.payload ->> 'event_id' ~ '^[0-9]{1,18}$' then (t.payload ->> 'event_id')::bigint end) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), array(select (p.subject_project)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_11_present, source_fact_14_exists, source_fact_30_values, source_fact_31_values, source_fact_35_required, source_fact_35_parties, source_fact_36_required, source_fact_36_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing) and (t.type = 'role.undelivered') and not source_11_present then
  raise exception 'the named parent of events is missing' using errcode = 'foreign_key_violation';
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type = 'message.delivery') and (t.payload ->> 'message_id') is not null and (t.payload ->> 'attempt') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.message_deliveries p where (p.message_id::text = t.payload ->> 'message_id') and (p.message_id = (case when (t.payload ->> 'message_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'message_id')::uuid end)) and (p.attempt::text = t.payload ->> 'attempt') order by p.message_id, p.attempt for key share;
  end if;
  with source_rows as materialized (select p.owner, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.message_deliveries p where (p.message_id::text = t.payload ->> 'message_id') and (p.message_id = (case when (t.payload ->> 'message_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'message_id')::uuid end)) and (p.attempt::text = t.payload ->> 'attempt') order by p.message_id, p.attempt) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_12_present, source_fact_12_exists, source_fact_28_values, source_fact_33_required, source_fact_33_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type = 'comment.delivery') and (t.payload ->> 'comment_id') is not null and (t.payload ->> 'attempt') is not null and (t.payload ->> 'target') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comment_deliveries p where (p.comment_id::text = t.payload ->> 'comment_id') and (p.comment_id = (case when (t.payload ->> 'comment_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'comment_id')::uuid end)) and (p.attempt::text = t.payload ->> 'attempt') and (p.target = t.payload ->> 'target') order by p.comment_id, p.target, p.attempt for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comment_deliveries p where (p.comment_id::text = t.payload ->> 'comment_id') and (p.comment_id = (case when (t.payload ->> 'comment_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'comment_id')::uuid end)) and (p.attempt::text = t.payload ->> 'attempt') and (p.target = t.payload ->> 'target') order by p.comment_id, p.target, p.attempt) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_13_exists, source_fact_29_values, source_fact_34_required, source_fact_34_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_26_values) as project union all select unnest(source_fact_27_values) as project union all select unnest(source_fact_26_values) as project union all select unnest(source_fact_28_values) as project union all select unnest(source_fact_29_values) as project union all select unnest(source_fact_30_values) as project union all select unnest(source_fact_31_values) as project) copied where project is not null and project <> '' order by project);
  if not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_4_exists and not source_fact_4_exists and not source_fact_11_exists and not source_fact_4_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_14_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_4_exists and not source_fact_4_exists and not source_fact_11_exists and not source_fact_4_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_14_exists)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_15_exists union all select source_fact_16_parties as parties where source_fact_16_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_15_exists union all select source_fact_16_parties as parties where source_fact_16_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_15_exists union all select source_fact_16_parties as parties where source_fact_16_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_17_project)::text as project, (source_fact_17_owner)::text as owner, (source_fact_17_parties)::text[] as parties, (case when source_fact_17_project is null and source_fact_17_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_17_project is null and source_fact_17_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_17_present union all select 1 as place, (source_fact_18_project)::text as project, (source_fact_18_owner)::text as owner, (source_fact_18_parties)::text[] as parties, (case when source_fact_18_project is null and source_fact_18_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_18_project is null and source_fact_18_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_18_present union all select 2 as place, (source_fact_19_project)::text as project, (source_fact_19_owner)::text as owner, (source_fact_19_parties)::text[] as parties, (case when source_fact_19_project is null and source_fact_19_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_19_project is null and source_fact_19_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_19_present union all select 3 as place, (source_fact_20_project)::text as project, (source_fact_20_owner)::text as owner, (source_fact_20_parties)::text[] as parties, (case when source_fact_20_project is null and source_fact_20_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_20_project is null and source_fact_20_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_20_present union all select 4 as place, (source_fact_21_project)::text as project, (source_fact_21_owner)::text as owner, (source_fact_21_parties)::text[] as parties, (case when source_fact_21_project is null and source_fact_21_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_21_project is null and source_fact_21_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_21_present union all select 5 as place, (source_fact_22_project)::text as project, (source_fact_22_owner)::text as owner, (source_fact_22_parties)::text[] as parties, (case when source_fact_22_project is null and source_fact_22_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_22_project is null and source_fact_22_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_22_present union all select 6 as place, (source_fact_23_project)::text as project, (source_fact_23_owner)::text as owner, (source_fact_23_parties)::text[] as parties, (case when source_fact_23_project is null and source_fact_23_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_23_project is null and source_fact_23_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_23_present union all select 7 as place, (source_fact_24_project)::text as project, (source_fact_24_owner)::text as owner, (source_fact_24_parties)::text[] as parties, (case when source_fact_24_project is null and source_fact_24_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_24_project is null and source_fact_24_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_24_present union all select 8 as place, (source_fact_25_project)::text as project, (source_fact_25_owner)::text as owner, (source_fact_25_parties)::text[] as parties, (case when source_fact_25_project is null and source_fact_25_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_25_project is null and source_fact_25_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_25_present union all select 9 as place, (source_fact_19_project)::text as project, (source_fact_19_owner)::text as owner, (source_fact_19_parties)::text[] as parties, (case when source_fact_19_project is null and source_fact_19_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_19_project is null and source_fact_19_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_19_present union all select 10 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 11 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_4_exists and not source_fact_4_exists and not source_fact_11_exists and not source_fact_4_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_14_exists)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_26_values) as project union all select unnest(source_fact_27_values) as project union all select unnest(source_fact_26_values) as project union all select unnest(source_fact_28_values) as project union all select unnest(source_fact_29_values) as project union all select unnest(source_fact_30_values) as project union all select unnest(source_fact_31_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_15_exists union all select source_fact_16_parties as parties where source_fact_16_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_15_exists union all select source_fact_16_parties as parties where source_fact_16_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_15_exists union all select source_fact_16_parties as parties where source_fact_16_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_17_project)::text as project, (source_fact_17_owner)::text as owner, (source_fact_17_parties)::text[] as parties, (case when source_fact_17_project is null and source_fact_17_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_17_project is null and source_fact_17_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_17_present union all select 1 as place, (source_fact_18_project)::text as project, (source_fact_18_owner)::text as owner, (source_fact_18_parties)::text[] as parties, (case when source_fact_18_project is null and source_fact_18_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_18_project is null and source_fact_18_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_18_present union all select 2 as place, (source_fact_19_project)::text as project, (source_fact_19_owner)::text as owner, (source_fact_19_parties)::text[] as parties, (case when source_fact_19_project is null and source_fact_19_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_19_project is null and source_fact_19_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_19_present union all select 3 as place, (source_fact_20_project)::text as project, (source_fact_20_owner)::text as owner, (source_fact_20_parties)::text[] as parties, (case when source_fact_20_project is null and source_fact_20_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_20_project is null and source_fact_20_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_20_present union all select 4 as place, (source_fact_21_project)::text as project, (source_fact_21_owner)::text as owner, (source_fact_21_parties)::text[] as parties, (case when source_fact_21_project is null and source_fact_21_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_21_project is null and source_fact_21_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_21_present union all select 5 as place, (source_fact_22_project)::text as project, (source_fact_22_owner)::text as owner, (source_fact_22_parties)::text[] as parties, (case when source_fact_22_project is null and source_fact_22_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_22_project is null and source_fact_22_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_22_present union all select 6 as place, (source_fact_23_project)::text as project, (source_fact_23_owner)::text as owner, (source_fact_23_parties)::text[] as parties, (case when source_fact_23_project is null and source_fact_23_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_23_project is null and source_fact_23_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_23_present union all select 7 as place, (source_fact_24_project)::text as project, (source_fact_24_owner)::text as owner, (source_fact_24_parties)::text[] as parties, (case when source_fact_24_project is null and source_fact_24_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_24_project is null and source_fact_24_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_24_present union all select 8 as place, (source_fact_25_project)::text as project, (source_fact_25_owner)::text as owner, (source_fact_25_parties)::text[] as parties, (case when source_fact_25_project is null and source_fact_25_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_25_project is null and source_fact_25_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_25_present union all select 9 as place, (source_fact_19_project)::text as project, (source_fact_19_owner)::text as owner, (source_fact_19_parties)::text[] as parties, (case when source_fact_19_project is null and source_fact_19_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_19_project is null and source_fact_19_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_19_present union all select 10 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 11 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.subject_project := old.subject_project;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_4_exists and not source_fact_4_exists and not source_fact_11_exists and not source_fact_4_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_14_exists)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_15_exists union all select source_fact_16_parties as parties where source_fact_16_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_15_exists union all select source_fact_16_parties as parties where source_fact_16_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_15_exists union all select source_fact_16_parties as parties where source_fact_16_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 1 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 3 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 4 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 5 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 6 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 7 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 8 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 9 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 10 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 11 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.subject_project := k.key_subject_project;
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
revoke all on function public.events_row_security_stamp() from public;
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
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing) then
if (t.issue_key) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing then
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
if tg_op = 'INSERT' or copy_replacing then
  perform 1 from public.events p where p.id = new.event_id for key share;
end if;
if (tg_op = 'INSERT' or copy_replacing) and not exists (select from public.events p where p.id = new.event_id and
  (p.issue_key = new.issue_key or (p.issue_key is null and exists (select from public.artifacts a where a.id = p.artifact_id and a.issue_key = new.issue_key)))) then
  raise exception 'the undelivered note source is missing or belongs to another issue' using errcode = 'foreign_key_violation';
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
lock table "public"."events",
  "public"."messages",
  "public"."outbox_role_undelivered_notes"
  in share row exclusive mode nowait;
create or replace trigger zz_row_security_stamp before insert or update of "actor", "artifact_id", "copied_owner_required", "copied_parties", "copied_project_keys", "issue_key", "owner", "parties", "payload", "project_key", "recipient_project", "subject_project", "target_owner_required", "target_parties", "target_project_keys", "type", "writer_decides", "writer_origin", "writer_person", "writer_project", "writer_project_known", "writer_recorded" on public.events for each row execute function public.events_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.events for each row when (((old.subject_project is null and old.owner is null) or old.target_project_keys is null) and ((new.subject_project is null and new.owner is null) or new.target_project_keys is null)) execute function public.events_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "author", "body", "copied_owner_required", "copied_parties", "copied_project_keys", "id", "in_reply_to", "issue_key", "owner", "parties", "project_key", "recipient_decided", "recipient_person", "recipient_project", "replies_to_block", "replies_to_quote", "target", "target_owner_required", "target_parties", "target_project_keys", "undelivered_event_ids", "undelivered_role", "writer_decides", "writer_origin", "writer_person", "writer_project", "writer_project_known", "writer_recorded" on public.messages for each row execute function public.messages_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.messages for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.messages_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "copied_owner_required", "copied_parties", "copied_project_keys", "event_id", "issue_key", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.outbox_role_undelivered_notes for each row execute function public.outbox_role_undelivered_notes_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.outbox_role_undelivered_notes for each row when (((old.project_key is null) or old.target_project_keys is null) and ((new.project_key is null) or new.target_project_keys is null)) execute function public.outbox_role_undelivered_notes_row_security_stamp();
