-- 20261227043000_session_tuple_marks.up.sql — marks for sessions named by more than 200 graph tuples, and updated session row-security functions.
set local lock_timeout = '500ms';
create table public.session_tuple_marks (
  session_id text primary key,
  place text not null default 'to',
  after_kind text,
  after_at timestamptz,
  after_seq bigint,
  done bigint not null default 0,
  changed_at timestamptz not null default now()
);
revoke all on public.session_tuple_marks from public, dispatch_app;
alter table public.session_tuple_marks enable row level security;
create policy dispatch_row_security on public.session_tuple_marks to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.session_tuple_marks using (not (select public.dispatch_request_role()));
create or replace function public.ask_block_refs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare t public.ask_block_refs; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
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
source_fact_44_exists boolean := false;
source_fact_45_required boolean := false; source_fact_45_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_16_exists boolean := false;
source_fact_30_required boolean := false; source_fact_30_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_17_exists boolean := false;
source_fact_31_required boolean := false; source_fact_31_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_48_values text[] := '{}'::text[];
source_fact_56_present boolean := false; source_fact_56_project text; source_fact_56_owner text; source_fact_56_parties text[];
source_6_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_fact_51_values text[] := '{}'::text[];
source_7_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_38_required boolean := false; source_fact_38_parties text[] := '{}'::text[];
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_fact_52_values text[] := '{}'::text[];
source_8_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_fact_33_required boolean := false; source_fact_33_parties text[] := '{}'::text[];
source_fact_49_values text[] := '{}'::text[];
source_9_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_fact_34_required boolean := false; source_fact_34_parties text[] := '{}'::text[];
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_fact_50_values text[] := '{}'::text[];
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
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];
source_fact_41_required boolean := false; source_fact_41_parties text[] := '{}'::text[];
source_fact_53_values text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_42_required boolean := false; source_fact_42_parties text[] := '{}'::text[];
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];
source_fact_54_values text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_46_required boolean := false; source_fact_46_parties text[] := '{}'::text[];
source_fact_47_required boolean := false; source_fact_47_parties text[] := '{}'::text[];
source_fact_55_values text[] := '{}'::text[];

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
if (t.to_kind = 'project') then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_12_values, source_fact_27_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_15_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key
      from public.agent_sessions p
      where (p.id = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_2_present, source_fact_13_values, source_fact_28_exists, source_fact_44_exists, source_fact_45_required, source_fact_45_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_13_values, source_fact_28_exists, source_fact_44_exists, source_fact_45_required, source_fact_45_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where ((p.ref_key = t.to_id or p.id::text = t.to_id))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_3_present, source_fact_1_values, source_fact_16_exists, source_fact_30_required, source_fact_30_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_values, source_fact_16_exists, source_fact_30_required, source_fact_30_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where (p.ref_key = split_part(t.to_id, '#', 1))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_4_present, source_fact_2_values, source_fact_17_exists, source_fact_31_required, source_fact_31_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_2_values, source_fact_17_exists, source_fact_31_required, source_fact_31_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id = t.ask_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_56.present, false), source_home_56.project, source_home_56.owner, source_home_56.parties
      into source_5_present, source_fact_48_values, source_fact_56_present, source_fact_56_project, source_fact_56_owner, source_fact_56_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_56 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id = t.ask_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_56.present, false), source_home_56.project, source_home_56.owner, source_home_56.parties into source_5_present, source_fact_48_values, source_fact_56_present, source_fact_56_project, source_fact_56_owner, source_fact_56_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_56 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_6_present, source_fact_5_values, source_fact_20_exists, source_fact_36_required, source_fact_36_parties, source_fact_37_required, source_fact_37_parties, source_fact_51_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_6_present, source_fact_5_values, source_fact_20_exists, source_fact_36_required, source_fact_36_parties, source_fact_37_required, source_fact_37_parties, source_fact_51_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_7_present, source_fact_6_values, source_fact_21_exists, source_fact_38_required, source_fact_38_parties, source_fact_39_required, source_fact_39_parties, source_fact_52_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_7_present, source_fact_6_values, source_fact_21_exists, source_fact_38_required, source_fact_38_parties, source_fact_39_required, source_fact_39_parties, source_fact_52_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = t.to_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_8_present, source_fact_3_values, source_fact_18_exists, source_fact_32_required, source_fact_32_parties, source_fact_33_required, source_fact_33_parties, source_fact_49_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_8_present, source_fact_3_values, source_fact_18_exists, source_fact_32_required, source_fact_32_parties, source_fact_33_required, source_fact_33_parties, source_fact_49_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_9_present, source_fact_4_values, source_fact_19_exists, source_fact_34_required, source_fact_34_parties, source_fact_35_required, source_fact_35_parties, source_fact_50_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_9_present, source_fact_4_values, source_fact_19_exists, source_fact_34_required, source_fact_34_parties, source_fact_35_required, source_fact_35_parties, source_fact_50_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key, p.target_project_keys
      from public.check_results p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null)
      into source_10_present, source_fact_9_values, source_fact_24_exists;
  else
    with source_rows as materialized (select p.project_key, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null) into source_10_present, source_fact_9_values, source_fact_24_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.components p
      where (p.project_key || '/' || p.id = t.to_id)
      order by p.project_key, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null)
      into source_11_present, source_fact_10_values, source_fact_25_exists;
  else
    with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_10_values, source_fact_25_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.handoffs p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null)
      into source_12_present, source_fact_11_values, source_fact_26_exists;
  else
    with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_12_present, source_fact_11_values, source_fact_26_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = t.to_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_13_present, source_fact_7_values, source_fact_22_exists, source_fact_40_required, source_fact_40_parties, source_fact_41_required, source_fact_41_parties, source_fact_53_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_13_present, source_fact_7_values, source_fact_22_exists, source_fact_40_required, source_fact_40_parties, source_fact_41_required, source_fact_41_parties, source_fact_53_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_14_present, source_fact_8_values, source_fact_23_exists, source_fact_42_required, source_fact_42_parties, source_fact_43_required, source_fact_43_parties, source_fact_54_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_14_present, source_fact_8_values, source_fact_23_exists, source_fact_42_required, source_fact_42_parties, source_fact_43_required, source_fact_43_parties, source_fact_54_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys
      from public.graph_nodes p
      where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id)
      order by p.kind, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_15_present, source_fact_14_values, source_fact_29_exists, source_fact_46_required, source_fact_46_parties, source_fact_47_required, source_fact_47_parties, source_fact_55_values;
  else
    with source_rows as materialized (select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_15_present, source_fact_14_values, source_fact_29_exists, source_fact_46_required, source_fact_46_parties, source_fact_47_required, source_fact_47_parties, source_fact_55_values;
  end if;
end if;
end if;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_48_values) as person union all select unnest(source_fact_49_values) as person union all select unnest(source_fact_50_values) as person union all select unnest(source_fact_51_values) as person union all select unnest(source_fact_52_values) as person union all select unnest(source_fact_53_values) as person union all select unnest(source_fact_54_values) as person union all select unnest(source_fact_55_values) as person union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_56_project)::text as project, (source_fact_56_owner)::text as owner, (source_fact_56_parties)::text[] as parties where source_fact_56_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_48_values) as person union all select unnest(source_fact_49_values) as person union all select unnest(source_fact_50_values) as person union all select unnest(source_fact_51_values) as person union all select unnest(source_fact_52_values) as person union all select unnest(source_fact_53_values) as person union all select unnest(source_fact_54_values) as person union all select unnest(source_fact_55_values) as person union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_56_project)::text as project, (source_fact_56_owner)::text as owner, (source_fact_56_parties)::text[] as parties where source_fact_56_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_key := k.key_target_project_key;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.ask_block_refs_row_security_stamp() from public;
create or replace function public.block_refs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare t public.block_refs; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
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
source_fact_44_exists boolean := false;
source_fact_45_required boolean := false; source_fact_45_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_55_present boolean := false; source_fact_55_project text; source_fact_55_owner text; source_fact_55_parties text[];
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
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_fact_50_values text[] := '{}'::text[];
source_7_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_38_required boolean := false; source_fact_38_parties text[] := '{}'::text[];
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_fact_51_values text[] := '{}'::text[];
source_8_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_fact_33_required boolean := false; source_fact_33_parties text[] := '{}'::text[];
source_fact_48_values text[] := '{}'::text[];
source_9_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_fact_34_required boolean := false; source_fact_34_parties text[] := '{}'::text[];
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_fact_49_values text[] := '{}'::text[];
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
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];
source_fact_41_required boolean := false; source_fact_41_parties text[] := '{}'::text[];
source_fact_52_values text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_42_required boolean := false; source_fact_42_parties text[] := '{}'::text[];
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];
source_fact_53_values text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_46_required boolean := false; source_fact_46_parties text[] := '{}'::text[];
source_fact_47_required boolean := false; source_fact_47_parties text[] := '{}'::text[];
source_fact_54_values text[] := '{}'::text[];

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
if (t.to_kind = 'project') then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_12_values, source_fact_27_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_15_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key
      from public.agent_sessions p
      where (p.id = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_2_present, source_fact_13_values, source_fact_28_exists, source_fact_44_exists, source_fact_45_required, source_fact_45_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_13_values, source_fact_28_exists, source_fact_44_exists, source_fact_45_required, source_fact_45_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where (p.id = t.artifact_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), coalesce(source_home_55.present, false), source_home_55.project, source_home_55.owner, source_home_55.parties
      into source_3_present, source_fact_55_present, source_fact_55_project, source_fact_55_owner, source_fact_55_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_55 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_55.present, false), source_home_55.project, source_home_55.owner, source_home_55.parties into source_3_present, source_fact_55_present, source_fact_55_project, source_fact_55_owner, source_fact_55_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_55 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where ((p.ref_key = t.to_id or p.id::text = t.to_id))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_4_present, source_fact_1_values, source_fact_16_exists, source_fact_30_required, source_fact_30_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_1_values, source_fact_16_exists, source_fact_30_required, source_fact_30_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where (p.ref_key = split_part(t.to_id, '#', 1))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_5_present, source_fact_2_values, source_fact_17_exists, source_fact_31_required, source_fact_31_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_5_present, source_fact_2_values, source_fact_17_exists, source_fact_31_required, source_fact_31_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_6_present, source_fact_5_values, source_fact_20_exists, source_fact_36_required, source_fact_36_parties, source_fact_37_required, source_fact_37_parties, source_fact_50_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_6_present, source_fact_5_values, source_fact_20_exists, source_fact_36_required, source_fact_36_parties, source_fact_37_required, source_fact_37_parties, source_fact_50_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_7_present, source_fact_6_values, source_fact_21_exists, source_fact_38_required, source_fact_38_parties, source_fact_39_required, source_fact_39_parties, source_fact_51_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_7_present, source_fact_6_values, source_fact_21_exists, source_fact_38_required, source_fact_38_parties, source_fact_39_required, source_fact_39_parties, source_fact_51_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = t.to_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_8_present, source_fact_3_values, source_fact_18_exists, source_fact_32_required, source_fact_32_parties, source_fact_33_required, source_fact_33_parties, source_fact_48_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_8_present, source_fact_3_values, source_fact_18_exists, source_fact_32_required, source_fact_32_parties, source_fact_33_required, source_fact_33_parties, source_fact_48_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_9_present, source_fact_4_values, source_fact_19_exists, source_fact_34_required, source_fact_34_parties, source_fact_35_required, source_fact_35_parties, source_fact_49_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_9_present, source_fact_4_values, source_fact_19_exists, source_fact_34_required, source_fact_34_parties, source_fact_35_required, source_fact_35_parties, source_fact_49_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key, p.target_project_keys
      from public.check_results p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null)
      into source_10_present, source_fact_9_values, source_fact_24_exists;
  else
    with source_rows as materialized (select p.project_key, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null) into source_10_present, source_fact_9_values, source_fact_24_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.components p
      where (p.project_key || '/' || p.id = t.to_id)
      order by p.project_key, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null)
      into source_11_present, source_fact_10_values, source_fact_25_exists;
  else
    with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_10_values, source_fact_25_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.handoffs p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null)
      into source_12_present, source_fact_11_values, source_fact_26_exists;
  else
    with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_12_present, source_fact_11_values, source_fact_26_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = t.to_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_13_present, source_fact_7_values, source_fact_22_exists, source_fact_40_required, source_fact_40_parties, source_fact_41_required, source_fact_41_parties, source_fact_52_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_13_present, source_fact_7_values, source_fact_22_exists, source_fact_40_required, source_fact_40_parties, source_fact_41_required, source_fact_41_parties, source_fact_52_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_14_present, source_fact_8_values, source_fact_23_exists, source_fact_42_required, source_fact_42_parties, source_fact_43_required, source_fact_43_parties, source_fact_53_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_14_present, source_fact_8_values, source_fact_23_exists, source_fact_42_required, source_fact_42_parties, source_fact_43_required, source_fact_43_parties, source_fact_53_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys
      from public.graph_nodes p
      where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id)
      order by p.kind, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_15_present, source_fact_14_values, source_fact_29_exists, source_fact_46_required, source_fact_46_parties, source_fact_47_required, source_fact_47_parties, source_fact_54_values;
  else
    with source_rows as materialized (select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_15_present, source_fact_14_values, source_fact_29_exists, source_fact_46_required, source_fact_46_parties, source_fact_47_required, source_fact_47_parties, source_fact_54_values;
  end if;
end if;
end if;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_48_values) as person union all select unnest(source_fact_49_values) as person union all select unnest(source_fact_50_values) as person union all select unnest(source_fact_51_values) as person union all select unnest(source_fact_52_values) as person union all select unnest(source_fact_53_values) as person union all select unnest(source_fact_54_values) as person union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_55_project)::text as project, (source_fact_55_owner)::text as owner, (source_fact_55_parties)::text[] as parties where source_fact_55_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_48_values) as person union all select unnest(source_fact_49_values) as person union all select unnest(source_fact_50_values) as person union all select unnest(source_fact_51_values) as person union all select unnest(source_fact_52_values) as person union all select unnest(source_fact_53_values) as person union all select unnest(source_fact_54_values) as person union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_55_project)::text as project, (source_fact_55_owner)::text as owner, (source_fact_55_parties)::text[] as parties where source_fact_55_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_key := k.key_target_project_key;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.block_refs_row_security_stamp() from public;
create or replace function public.comment_block_refs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare t public.comment_block_refs; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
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
source_fact_44_exists boolean := false;
source_fact_45_required boolean := false; source_fact_45_parties text[] := '{}'::text[];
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
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_fact_51_values text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_38_required boolean := false; source_fact_38_parties text[] := '{}'::text[];
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_fact_52_values text[] := '{}'::text[];
source_7_present boolean := false;
source_fact_48_values text[] := '{}'::text[];
source_fact_56_present boolean := false; source_fact_56_project text; source_fact_56_owner text; source_fact_56_parties text[];
source_8_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_fact_33_required boolean := false; source_fact_33_parties text[] := '{}'::text[];
source_fact_49_values text[] := '{}'::text[];
source_9_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_fact_34_required boolean := false; source_fact_34_parties text[] := '{}'::text[];
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_fact_50_values text[] := '{}'::text[];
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
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];
source_fact_41_required boolean := false; source_fact_41_parties text[] := '{}'::text[];
source_fact_53_values text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_42_required boolean := false; source_fact_42_parties text[] := '{}'::text[];
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];
source_fact_54_values text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_46_required boolean := false; source_fact_46_parties text[] := '{}'::text[];
source_fact_47_required boolean := false; source_fact_47_parties text[] := '{}'::text[];
source_fact_55_values text[] := '{}'::text[];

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
if (t.to_kind = 'project') then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_12_values, source_fact_27_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_15_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key
      from public.agent_sessions p
      where (p.id = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_2_present, source_fact_13_values, source_fact_28_exists, source_fact_44_exists, source_fact_45_required, source_fact_45_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_13_values, source_fact_28_exists, source_fact_44_exists, source_fact_45_required, source_fact_45_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where ((p.ref_key = t.to_id or p.id::text = t.to_id))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_3_present, source_fact_1_values, source_fact_16_exists, source_fact_30_required, source_fact_30_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_values, source_fact_16_exists, source_fact_30_required, source_fact_30_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where (p.ref_key = split_part(t.to_id, '#', 1))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_4_present, source_fact_2_values, source_fact_17_exists, source_fact_31_required, source_fact_31_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_2_values, source_fact_17_exists, source_fact_31_required, source_fact_31_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_5_present, source_fact_5_values, source_fact_20_exists, source_fact_36_required, source_fact_36_parties, source_fact_37_required, source_fact_37_parties, source_fact_51_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_5_present, source_fact_5_values, source_fact_20_exists, source_fact_36_required, source_fact_36_parties, source_fact_37_required, source_fact_37_parties, source_fact_51_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_6_present, source_fact_6_values, source_fact_21_exists, source_fact_38_required, source_fact_38_parties, source_fact_39_required, source_fact_39_parties, source_fact_52_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_6_present, source_fact_6_values, source_fact_21_exists, source_fact_38_required, source_fact_38_parties, source_fact_39_required, source_fact_39_parties, source_fact_52_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.comments p
      where (p.id = t.comment_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_56.present, false), source_home_56.project, source_home_56.owner, source_home_56.parties
      into source_7_present, source_fact_48_values, source_fact_56_present, source_fact_56_project, source_fact_56_owner, source_fact_56_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_56 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.comments p where (p.id = t.comment_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_56.present, false), source_home_56.project, source_home_56.owner, source_home_56.parties into source_7_present, source_fact_48_values, source_fact_56_present, source_fact_56_project, source_fact_56_owner, source_fact_56_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_56 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = t.to_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_8_present, source_fact_3_values, source_fact_18_exists, source_fact_32_required, source_fact_32_parties, source_fact_33_required, source_fact_33_parties, source_fact_49_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_8_present, source_fact_3_values, source_fact_18_exists, source_fact_32_required, source_fact_32_parties, source_fact_33_required, source_fact_33_parties, source_fact_49_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_9_present, source_fact_4_values, source_fact_19_exists, source_fact_34_required, source_fact_34_parties, source_fact_35_required, source_fact_35_parties, source_fact_50_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_9_present, source_fact_4_values, source_fact_19_exists, source_fact_34_required, source_fact_34_parties, source_fact_35_required, source_fact_35_parties, source_fact_50_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key, p.target_project_keys
      from public.check_results p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null)
      into source_10_present, source_fact_9_values, source_fact_24_exists;
  else
    with source_rows as materialized (select p.project_key, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null) into source_10_present, source_fact_9_values, source_fact_24_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.components p
      where (p.project_key || '/' || p.id = t.to_id)
      order by p.project_key, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null)
      into source_11_present, source_fact_10_values, source_fact_25_exists;
  else
    with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_10_values, source_fact_25_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.handoffs p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null)
      into source_12_present, source_fact_11_values, source_fact_26_exists;
  else
    with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_12_present, source_fact_11_values, source_fact_26_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = t.to_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_13_present, source_fact_7_values, source_fact_22_exists, source_fact_40_required, source_fact_40_parties, source_fact_41_required, source_fact_41_parties, source_fact_53_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_13_present, source_fact_7_values, source_fact_22_exists, source_fact_40_required, source_fact_40_parties, source_fact_41_required, source_fact_41_parties, source_fact_53_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_14_present, source_fact_8_values, source_fact_23_exists, source_fact_42_required, source_fact_42_parties, source_fact_43_required, source_fact_43_parties, source_fact_54_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_14_present, source_fact_8_values, source_fact_23_exists, source_fact_42_required, source_fact_42_parties, source_fact_43_required, source_fact_43_parties, source_fact_54_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys
      from public.graph_nodes p
      where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id)
      order by p.kind, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_15_present, source_fact_14_values, source_fact_29_exists, source_fact_46_required, source_fact_46_parties, source_fact_47_required, source_fact_47_parties, source_fact_55_values;
  else
    with source_rows as materialized (select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_15_present, source_fact_14_values, source_fact_29_exists, source_fact_46_required, source_fact_46_parties, source_fact_47_required, source_fact_47_parties, source_fact_55_values;
  end if;
end if;
end if;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_48_values) as person union all select unnest(source_fact_49_values) as person union all select unnest(source_fact_50_values) as person union all select unnest(source_fact_51_values) as person union all select unnest(source_fact_52_values) as person union all select unnest(source_fact_53_values) as person union all select unnest(source_fact_54_values) as person union all select unnest(source_fact_55_values) as person union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_56_project)::text as project, (source_fact_56_owner)::text as owner, (source_fact_56_parties)::text[] as parties where source_fact_56_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_48_values) as person union all select unnest(source_fact_49_values) as person union all select unnest(source_fact_50_values) as person union all select unnest(source_fact_51_values) as person union all select unnest(source_fact_52_values) as person union all select unnest(source_fact_53_values) as person union all select unnest(source_fact_54_values) as person union all select unnest(source_fact_55_values) as person union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_56_project)::text as project, (source_fact_56_owner)::text as owner, (source_fact_56_parties)::text[] as parties where source_fact_56_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_key := k.key_target_project_key;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.comment_block_refs_row_security_stamp() from public;
create or replace function public.events_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare t public.events; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_6_exists boolean := false;
source_fact_49_present boolean := false; source_fact_49_project text; source_fact_49_owner text; source_fact_49_parties text[];
source_1_present boolean := false;
source_fact_5_exists boolean := false;
source_fact_48_present boolean := false; source_fact_48_project text; source_fact_48_owner text; source_fact_48_parties text[];
source_2_present boolean := false;
source_fact_7_exists boolean := false;
source_fact_50_present boolean := false; source_fact_50_project text; source_fact_50_owner text; source_fact_50_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_15_required boolean := false; source_fact_15_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_9_exists boolean := false;
source_fact_52_present boolean := false; source_fact_52_project text; source_fact_52_owner text; source_fact_52_parties text[];
source_5_present boolean := false;
source_fact_8_exists boolean := false;
source_fact_51_present boolean := false; source_fact_51_project text; source_fact_51_owner text; source_fact_51_parties text[];
source_6_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_38_values text[] := '{}'::text[];
source_fact_45_present boolean := false; source_fact_45_project text; source_fact_45_owner text; source_fact_45_parties text[];
source_7_present boolean := false;
source_fact_18_values text[] := '{}'::text[];
source_fact_28_required boolean := false; source_fact_28_parties text[] := '{}'::text[];
source_8_present boolean := false;
source_fact_3_exists boolean := false;
source_fact_19_values text[] := '{}'::text[];
source_fact_29_required boolean := false; source_fact_29_parties text[] := '{}'::text[];
source_fact_30_required boolean := false; source_fact_30_parties text[] := '{}'::text[];
source_fact_39_values text[] := '{}'::text[];
source_fact_46_present boolean := false; source_fact_46_project text; source_fact_46_owner text; source_fact_46_parties text[];
source_9_present boolean := false;
source_fact_10_exists boolean := false;
source_fact_16_values text[] := '{}'::text[];
source_fact_24_required boolean := false; source_fact_24_parties text[] := '{}'::text[];
source_fact_25_required boolean := false; source_fact_25_parties text[] := '{}'::text[];
source_fact_41_values text[] := '{}'::text[];
source_10_present boolean := false;
source_fact_4_exists boolean := false;
source_fact_17_values text[] := '{}'::text[];
source_fact_26_required boolean := false; source_fact_26_parties text[] := '{}'::text[];
source_fact_27_required boolean := false; source_fact_27_parties text[] := '{}'::text[];
source_fact_40_values text[] := '{}'::text[];
source_fact_47_present boolean := false; source_fact_47_project text; source_fact_47_owner text; source_fact_47_parties text[];
source_11_present boolean := false;
source_fact_13_exists boolean := false;
source_fact_22_values text[] := '{}'::text[];
source_fact_23_values text[] := '{}'::text[];
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_fact_44_values text[] := '{}'::text[];
source_12_present boolean := false;
source_fact_11_exists boolean := false;
source_fact_20_values text[] := '{}'::text[];
source_fact_31_required boolean := false; source_fact_31_parties text[] := '{}'::text[];
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_fact_42_values text[] := '{}'::text[];
source_13_present boolean := false;
source_fact_12_exists boolean := false;
source_fact_21_values text[] := '{}'::text[];
source_fact_33_required boolean := false; source_fact_33_parties text[] := '{}'::text[];
source_fact_34_required boolean := false; source_fact_34_parties text[] := '{}'::text[];
source_fact_43_values text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.actor is distinct from old.actor or new.payload is distinct from old.payload or new.type is distinct from old.type or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id or new.project_key is distinct from old.project_key or new.writer_person is distinct from old.writer_person or new.writer_project is distinct from old.writer_project or new.writer_recorded is distinct from old.writer_recorded); copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null; end if;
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
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.actor)->>'project';
    new.writer_person := case when (t.actor)->>'kind' = 'user' then (t.actor)->>'id' end;
    new.writer_recorded := false;
  end if;
end if;
t := new;
select * into recorded_writer from public.dispatch_writer_keys((t.actor)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text, (null::text)::text);
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := recorded_writer.writer_project;
  new.writer_project_known := recorded_writer.writer_project_known;
  new.recipient_project := recorded_writer.recipient_project;
end if;
t := new;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null then
if true then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project_key) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_49.present, false), source_home_49.project, source_home_49.owner, source_home_49.parties into source_0_present, source_fact_6_exists, source_fact_49_present, source_fact_49_project, source_fact_49_owner, source_fact_49_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_49 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null then
if (t.type in ('child.added', 'child.status', 'child.removed')) then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.payload ->> 'child_key') order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_48.present, false), source_home_48.project, source_home_48.owner, source_home_48.parties into source_1_present, source_fact_5_exists, source_fact_48_present, source_fact_48_project, source_fact_48_owner, source_fact_48_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_48 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_50.present, false), source_home_50.project, source_home_50.owner, source_home_50.parties into source_2_present, source_fact_7_exists, source_fact_50_present, source_fact_50_project, source_fact_50_owner, source_fact_50_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_50 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'user_agent_state.updated') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key
      from public.agent_sessions p
      where (p.id = (t.payload ->> 'session_id'))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_3_present, source_fact_0_values, source_fact_1_exists, source_fact_14_exists, source_fact_15_required, source_fact_15_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = (t.payload ->> 'session_id')) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_0_values, source_fact_1_exists, source_fact_14_exists, source_fact_15_required, source_fact_15_parties;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if (t.type = 'references.published') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key
      from public.artifact_versions p
      where (p.artifact_id::text = t.payload ->> 'artifact_id') and (p.number::text = t.payload ->> 'version')
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), coalesce(source_home_52.present, false), source_home_52.project, source_home_52.owner, source_home_52.parties
      into source_4_present, source_fact_9_exists, source_fact_52_present, source_fact_52_project, source_fact_52_owner, source_fact_52_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_52 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key from public.artifact_versions p where (p.artifact_id::text = t.payload ->> 'artifact_id') and (p.number::text = t.payload ->> 'version') order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), coalesce(source_home_52.present, false), source_home_52.project, source_home_52.owner, source_home_52.parties into source_4_present, source_fact_9_exists, source_fact_52_present, source_fact_52_project, source_fact_52_owner, source_fact_52_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_52 on true;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where (p.id = t.artifact_id) and (p.session_id is null) and (p.project_key is not null)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_51.present, false), source_home_51.project, source_home_51.owner, source_home_51.parties
      into source_5_present, source_fact_8_exists, source_fact_51_present, source_fact_51_project, source_fact_51_owner, source_fact_51_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_51 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) and (p.session_id is null) and (p.project_key is not null) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_51.present, false), source_home_51.project, source_home_51.owner, source_home_51.parties into source_5_present, source_fact_8_exists, source_fact_51_present, source_fact_51_project, source_fact_51_owner, source_fact_51_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_51 on true;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if (t.type like 'ask.%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id'))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_45.present, false), source_home_45.project, source_home_45.owner, source_home_45.parties
      into source_6_present, source_fact_2_exists, source_fact_38_values, source_fact_45_present, source_fact_45_project, source_fact_45_owner, source_fact_45_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_45 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_45.present, false), source_home_45.project, source_home_45.owner, source_home_45.parties into source_6_present, source_fact_2_exists, source_fact_38_values, source_fact_45_present, source_fact_45_project, source_fact_45_owner, source_fact_45_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_45 on true;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if (t.type = 'ask.edited') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    with source_rows as materialized (
      select p.previous_parties, p.previous_project_key
      from public.asks p
      where (p.id::text = t.payload ->> 'id')
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.previous_project_key)::text from source_rows p), exists (select from (select p.previous_parties as parties from source_rows p where p.previous_project_key is null and p.previous_parties is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.previous_parties as parties from source_rows p where p.previous_project_key is null and p.previous_parties is not null) source) candidates
		where not exists (select from (select p.previous_parties as parties from source_rows p where p.previous_project_key is null and p.previous_parties is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_7_present, source_fact_18_values, source_fact_28_required, source_fact_28_parties;
  else
    with source_rows as materialized (select p.previous_parties, p.previous_project_key from public.asks p where (p.id::text = t.payload ->> 'id') order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.previous_project_key)::text from source_rows p), exists (select from (select p.previous_parties as parties from source_rows p where p.previous_project_key is null and p.previous_parties is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.previous_parties as parties from source_rows p where p.previous_project_key is null and p.previous_parties is not null) source) candidates
		where not exists (select from (select p.previous_parties as parties from source_rows p where p.previous_project_key is null and p.previous_parties is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_7_present, source_fact_18_values, source_fact_28_required, source_fact_28_parties;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if (t.type like 'comment.%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_owner_required, p.target_parties, p.target_project_keys
      from public.comments p
      where (p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id'))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_46.present, false), source_home_46.project, source_home_46.owner, source_home_46.parties
      into source_8_present, source_fact_3_exists, source_fact_19_values, source_fact_29_required, source_fact_29_parties, source_fact_30_required, source_fact_30_parties, source_fact_39_values, source_fact_46_present, source_fact_46_project, source_fact_46_owner, source_fact_46_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_46 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_46.present, false), source_home_46.project, source_home_46.owner, source_home_46.parties into source_8_present, source_fact_3_exists, source_fact_19_values, source_fact_29_required, source_fact_29_parties, source_fact_30_required, source_fact_30_parties, source_fact_39_values, source_fact_46_present, source_fact_46_project, source_fact_46_owner, source_fact_46_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_46 on true;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if (t.type like 'comment.%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    with source_rows as materialized (
      select p.owner, p.project_key, p.reader_person, p.target_owner_required, p.target_parties, p.target_project_keys
      from public.comments p
      where (p.id::text = t.payload ->> 'id')
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_9_present, source_fact_10_exists, source_fact_16_values, source_fact_24_required, source_fact_24_parties, source_fact_25_required, source_fact_25_parties, source_fact_41_values;
  else
    with source_rows as materialized (select p.owner, p.project_key, p.reader_person, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.payload ->> 'id') order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_9_present, source_fact_10_exists, source_fact_16_values, source_fact_24_required, source_fact_24_parties, source_fact_25_required, source_fact_25_parties, source_fact_41_values;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if (t.type like 'message.%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_owner_required, p.target_parties, p.target_project_keys
      from public.messages p
      where (p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id'))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_47.present, false), source_home_47.project, source_home_47.owner, source_home_47.parties
      into source_10_present, source_fact_4_exists, source_fact_17_values, source_fact_26_required, source_fact_26_parties, source_fact_27_required, source_fact_27_parties, source_fact_40_values, source_fact_47_present, source_fact_47_project, source_fact_47_owner, source_fact_47_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_47 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_47.present, false), source_home_47.project, source_home_47.owner, source_home_47.parties into source_10_present, source_fact_4_exists, source_fact_17_values, source_fact_26_required, source_fact_26_parties, source_fact_27_required, source_fact_27_parties, source_fact_40_values, source_fact_47_present, source_fact_47_project, source_fact_47_owner, source_fact_47_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_47 on true;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    with source_rows as materialized (
      select p.owner, p.parties, p.reader_person, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys
      from public.events p
      where (p.id = case when t.type = 'role.undelivered' and t.payload ->> 'event_id' ~ '^[0-9]{1,18}$' then (t.payload ->> 'event_id')::bigint end)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), array(select (p.subject_project)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_11_present, source_fact_13_exists, source_fact_22_values, source_fact_23_values, source_fact_35_required, source_fact_35_parties, source_fact_36_required, source_fact_36_parties, source_fact_37_required, source_fact_37_parties, source_fact_44_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.reader_person, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.events p where (p.id = case when t.type = 'role.undelivered' and t.payload ->> 'event_id' ~ '^[0-9]{1,18}$' then (t.payload ->> 'event_id')::bigint end) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), array(select (p.subject_project)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_11_present, source_fact_13_exists, source_fact_22_values, source_fact_23_values, source_fact_35_required, source_fact_35_parties, source_fact_36_required, source_fact_36_parties, source_fact_37_required, source_fact_37_parties, source_fact_44_values;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing) and (t.type = 'role.undelivered') and not source_11_present then
  raise exception 'the named parent of events is missing' using errcode = 'foreign_key_violation';
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if (t.type = 'message.delivery') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    with source_rows as materialized (
      select p.owner, p.project_key, p.reader_person, p.target_owner_required, p.target_parties, p.target_project_keys
      from public.message_deliveries p
      where (p.message_id::text = t.payload ->> 'message_id') and (p.attempt::text = t.payload ->> 'attempt')
      order by p.message_id, p.attempt
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_12_present, source_fact_11_exists, source_fact_20_values, source_fact_31_required, source_fact_31_parties, source_fact_32_required, source_fact_32_parties, source_fact_42_values;
  else
    with source_rows as materialized (select p.owner, p.project_key, p.reader_person, p.target_owner_required, p.target_parties, p.target_project_keys from public.message_deliveries p where (p.message_id::text = t.payload ->> 'message_id') and (p.attempt::text = t.payload ->> 'attempt') order by p.message_id, p.attempt) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_12_present, source_fact_11_exists, source_fact_20_values, source_fact_31_required, source_fact_31_parties, source_fact_32_required, source_fact_32_parties, source_fact_42_values;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if (t.type = 'comment.delivery') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    with source_rows as materialized (
      select p.owner, p.project_key, p.reader_person, p.target_owner_required, p.target_parties, p.target_project_keys
      from public.comment_deliveries p
      where (p.comment_id::text = t.payload ->> 'comment_id') and (p.attempt::text = t.payload ->> 'attempt') and (p.target = t.payload ->> 'target')
      order by p.comment_id, p.target, p.attempt
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_13_present, source_fact_12_exists, source_fact_21_values, source_fact_33_required, source_fact_33_parties, source_fact_34_required, source_fact_34_parties, source_fact_43_values;
  else
    with source_rows as materialized (select p.owner, p.project_key, p.reader_person, p.target_owner_required, p.target_parties, p.target_project_keys from public.comment_deliveries p where (p.comment_id::text = t.payload ->> 'comment_id') and (p.attempt::text = t.payload ->> 'attempt') and (p.target = t.payload ->> 'target') order by p.comment_id, p.target, p.attempt) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_13_present, source_fact_12_exists, source_fact_21_values, source_fact_33_required, source_fact_33_parties, source_fact_34_required, source_fact_34_parties, source_fact_43_values;
  end if;
end if;
end if;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select unnest(source_fact_38_values) as person union all select unnest(source_fact_39_values) as person union all select unnest(source_fact_40_values) as person union all select unnest(source_fact_40_values) as person union all select unnest(source_fact_41_values) as person union all select unnest(source_fact_40_values) as person union all select unnest(source_fact_39_values) as person union all select unnest(source_fact_40_values) as person union all select unnest(source_fact_42_values) as person union all select unnest(source_fact_43_values) as person union all select unnest(source_fact_44_values) as person union all select unnest(source_fact_44_values) as person) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project) copied where project is not null and project <> '' order by project);
  if not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_4_exists and not source_fact_10_exists and not source_fact_4_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_13_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_36_parties as parties where source_fact_36_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_36_parties as parties where source_fact_36_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_36_parties as parties where source_fact_36_required union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_4_exists and not source_fact_10_exists and not source_fact_4_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_13_exists)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_14_exists union all select source_fact_15_parties as parties where source_fact_15_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_36_parties as parties where source_fact_36_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_14_exists union all select source_fact_15_parties as parties where source_fact_15_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_36_parties as parties where source_fact_36_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_14_exists union all select source_fact_15_parties as parties where source_fact_15_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_36_parties as parties where source_fact_36_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person union all select person from (select unnest(source_fact_38_values) as person union all select unnest(source_fact_39_values) as person union all select unnest(source_fact_40_values) as person union all select unnest(source_fact_40_values) as person union all select unnest(source_fact_41_values) as person union all select unnest(source_fact_40_values) as person union all select unnest(source_fact_39_values) as person union all select unnest(source_fact_40_values) as person union all select unnest(source_fact_42_values) as person union all select unnest(source_fact_43_values) as person union all select unnest(source_fact_44_values) as person union all select unnest(source_fact_44_values) as person) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_45_project)::text as project, (source_fact_45_owner)::text as owner, (source_fact_45_parties)::text[] as parties, (case when source_fact_45_project is null and source_fact_45_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_45_project is null and source_fact_45_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_45_present union all select 1 as place, (source_fact_46_project)::text as project, (source_fact_46_owner)::text as owner, (source_fact_46_parties)::text[] as parties, (case when source_fact_46_project is null and source_fact_46_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_46_project is null and source_fact_46_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_46_present union all select 2 as place, (source_fact_47_project)::text as project, (source_fact_47_owner)::text as owner, (source_fact_47_parties)::text[] as parties, (case when source_fact_47_project is null and source_fact_47_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_47_project is null and source_fact_47_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_47_present union all select 3 as place, (source_fact_48_project)::text as project, (source_fact_48_owner)::text as owner, (source_fact_48_parties)::text[] as parties, (case when source_fact_48_project is null and source_fact_48_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_48_project is null and source_fact_48_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_48_present union all select 4 as place, (source_fact_49_project)::text as project, (source_fact_49_owner)::text as owner, (source_fact_49_parties)::text[] as parties, (case when source_fact_49_project is null and source_fact_49_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_49_project is null and source_fact_49_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_49_present union all select 5 as place, (source_fact_50_project)::text as project, (source_fact_50_owner)::text as owner, (source_fact_50_parties)::text[] as parties, (case when source_fact_50_project is null and source_fact_50_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_50_project is null and source_fact_50_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_50_present union all select 6 as place, (source_fact_51_project)::text as project, (source_fact_51_owner)::text as owner, (source_fact_51_parties)::text[] as parties, (case when source_fact_51_project is null and source_fact_51_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_51_project is null and source_fact_51_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_51_present union all select 7 as place, (source_fact_52_project)::text as project, (source_fact_52_owner)::text as owner, (source_fact_52_parties)::text[] as parties, (case when source_fact_52_project is null and source_fact_52_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_52_project is null and source_fact_52_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_52_present union all select 8 as place, (source_fact_47_project)::text as project, (source_fact_47_owner)::text as owner, (source_fact_47_parties)::text[] as parties, (case when source_fact_47_project is null and source_fact_47_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_47_project is null and source_fact_47_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_47_present union all select 9 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 10 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
t.subject_project := old.subject_project;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_4_exists and not source_fact_10_exists and not source_fact_4_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_13_exists)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_14_exists union all select source_fact_15_parties as parties where source_fact_15_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_14_exists union all select source_fact_15_parties as parties where source_fact_15_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_14_exists union all select source_fact_15_parties as parties where source_fact_15_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 1 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 3 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 4 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 5 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 6 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 7 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 8 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 9 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 10 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.reader_person := k.key_reader_person;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
return new;
end
$$;
revoke all on function public.events_row_security_stamp() from public;
create or replace function public.graph_tuples_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare t public.graph_tuples; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_15_exists boolean := false;
source_2_present boolean := false;
source_fact_59_present boolean := false; source_fact_59_project text; source_fact_59_owner text; source_fact_59_parties text[];
source_3_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_fact_46_exists boolean := false;
source_fact_47_required boolean := false; source_fact_47_parties text[] := '{}'::text[];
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
source_fact_38_required boolean := false; source_fact_38_parties text[] := '{}'::text[];
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_fact_53_values text[] := '{}'::text[];
source_7_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];
source_fact_41_required boolean := false; source_fact_41_parties text[] := '{}'::text[];
source_fact_54_values text[] := '{}'::text[];
source_8_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_fact_34_required boolean := false; source_fact_34_parties text[] := '{}'::text[];
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_fact_51_values text[] := '{}'::text[];
source_9_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_fact_52_values text[] := '{}'::text[];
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
source_fact_42_required boolean := false; source_fact_42_parties text[] := '{}'::text[];
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];
source_fact_55_values text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_44_required boolean := false; source_fact_44_parties text[] := '{}'::text[];
source_fact_45_required boolean := false; source_fact_45_parties text[] := '{}'::text[];
source_fact_56_values text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_50_values text[] := '{}'::text[];
source_fact_58_present boolean := false; source_fact_58_project text; source_fact_58_owner text; source_fact_58_parties text[];
source_16_present boolean := false;
source_fact_30_exists boolean := false;
source_fact_63_values text[] := '{}'::text[];
source_fact_65_present boolean := false; source_fact_65_project text; source_fact_65_owner text; source_fact_65_parties text[];
source_17_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_48_required boolean := false; source_fact_48_parties text[] := '{}'::text[];
source_fact_49_required boolean := false; source_fact_49_parties text[] := '{}'::text[];
source_fact_57_values text[] := '{}'::text[];
source_18_present boolean := false;
source_fact_31_exists boolean := false;
source_fact_60_values text[] := '{}'::text[];
source_fact_61_required boolean := false; source_fact_61_parties text[] := '{}'::text[];
source_fact_62_required boolean := false; source_fact_62_parties text[] := '{}'::text[];
source_fact_64_values text[] := '{}'::text[];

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
if (t.to_kind = 'project') then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_12_values, source_fact_27_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_15_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind <> 'value') and (t.from_kind = 'session') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.from_id) and (not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.from_id) and (not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_59.present, false), source_home_59.project, source_home_59.owner, source_home_59.parties into source_2_present, source_fact_59_present, source_fact_59_project, source_fact_59_owner, source_fact_59_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_59 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key
      from public.agent_sessions p
      where (p.id = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_3_present, source_fact_13_values, source_fact_28_exists, source_fact_46_exists, source_fact_47_required, source_fact_47_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_13_values, source_fact_28_exists, source_fact_46_exists, source_fact_47_required, source_fact_47_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where ((p.ref_key = t.to_id or p.id::text = t.to_id))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_4_present, source_fact_1_values, source_fact_16_exists, source_fact_32_required, source_fact_32_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_1_values, source_fact_16_exists, source_fact_32_required, source_fact_32_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where (p.ref_key = split_part(t.to_id, '#', 1))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_5_present, source_fact_2_values, source_fact_17_exists, source_fact_33_required, source_fact_33_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_5_present, source_fact_2_values, source_fact_17_exists, source_fact_33_required, source_fact_33_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_6_present, source_fact_5_values, source_fact_20_exists, source_fact_38_required, source_fact_38_parties, source_fact_39_required, source_fact_39_parties, source_fact_53_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_6_present, source_fact_5_values, source_fact_20_exists, source_fact_38_required, source_fact_38_parties, source_fact_39_required, source_fact_39_parties, source_fact_53_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_7_present, source_fact_6_values, source_fact_21_exists, source_fact_40_required, source_fact_40_parties, source_fact_41_required, source_fact_41_parties, source_fact_54_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_7_present, source_fact_6_values, source_fact_21_exists, source_fact_40_required, source_fact_40_parties, source_fact_41_required, source_fact_41_parties, source_fact_54_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = t.to_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_8_present, source_fact_3_values, source_fact_18_exists, source_fact_34_required, source_fact_34_parties, source_fact_35_required, source_fact_35_parties, source_fact_51_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_8_present, source_fact_3_values, source_fact_18_exists, source_fact_34_required, source_fact_34_parties, source_fact_35_required, source_fact_35_parties, source_fact_51_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_9_present, source_fact_4_values, source_fact_19_exists, source_fact_36_required, source_fact_36_parties, source_fact_37_required, source_fact_37_parties, source_fact_52_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_9_present, source_fact_4_values, source_fact_19_exists, source_fact_36_required, source_fact_36_parties, source_fact_37_required, source_fact_37_parties, source_fact_52_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key, p.target_project_keys
      from public.check_results p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null)
      into source_10_present, source_fact_9_values, source_fact_24_exists;
  else
    with source_rows as materialized (select p.project_key, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null) into source_10_present, source_fact_9_values, source_fact_24_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.components p
      where (p.project_key || '/' || p.id = t.to_id)
      order by p.project_key, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null)
      into source_11_present, source_fact_10_values, source_fact_25_exists;
  else
    with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_10_values, source_fact_25_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.handoffs p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null)
      into source_12_present, source_fact_11_values, source_fact_26_exists;
  else
    with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_12_present, source_fact_11_values, source_fact_26_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = t.to_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_13_present, source_fact_7_values, source_fact_22_exists, source_fact_42_required, source_fact_42_parties, source_fact_43_required, source_fact_43_parties, source_fact_55_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_13_present, source_fact_7_values, source_fact_22_exists, source_fact_42_required, source_fact_42_parties, source_fact_43_required, source_fact_43_parties, source_fact_55_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_14_present, source_fact_8_values, source_fact_23_exists, source_fact_44_required, source_fact_44_parties, source_fact_45_required, source_fact_45_parties, source_fact_56_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_14_present, source_fact_8_values, source_fact_23_exists, source_fact_44_required, source_fact_44_parties, source_fact_45_required, source_fact_45_parties, source_fact_56_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind <> 'value') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.reader_person, p.subject_parties, p.subject_project
      from public.graph_nodes p
      where (p.kind = t.from_kind) and (p.id = t.from_id)
      order by p.kind, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_58.present, false), source_home_58.project, source_home_58.owner, source_home_58.parties
      into source_15_present, source_fact_50_values, source_fact_58_present, source_fact_58_project, source_fact_58_owner, source_fact_58_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.subject_parties)::text[] as parties from source_rows p order by project limit 1) source_home_58 on true;
  else
    with source_rows as materialized (select p.owner, p.reader_person, p.subject_parties, p.subject_project from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_58.present, false), source_home_58.project, source_home_58.owner, source_home_58.parties into source_15_present, source_fact_50_values, source_fact_58_present, source_fact_58_project, source_fact_58_owner, source_fact_58_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.subject_parties)::text[] as parties from source_rows p order by project limit 1) source_home_58 on true;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if (t.to_kind = 'value') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.to_kind is distinct from old.to_kind) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    with source_rows as materialized (
      select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys
      from public.graph_nodes p
      where (p.kind = t.from_kind) and (p.id = t.from_id)
      order by p.kind, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_65.present, false), source_home_65.project, source_home_65.owner, source_home_65.parties
      into source_16_present, source_fact_30_exists, source_fact_63_values, source_fact_65_present, source_fact_65_project, source_fact_65_owner, source_fact_65_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.subject_parties)::text[] as parties from source_rows p order by project limit 1) source_home_65 on true;
  else
    with source_rows as materialized (select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_65.present, false), source_home_65.project, source_home_65.owner, source_home_65.parties into source_16_present, source_fact_30_exists, source_fact_63_values, source_fact_65_present, source_fact_65_project, source_fact_65_owner, source_fact_65_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.subject_parties)::text[] as parties from source_rows p order by project limit 1) source_home_65 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys
      from public.graph_nodes p
      where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id)
      order by p.kind, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_17_present, source_fact_14_values, source_fact_29_exists, source_fact_48_required, source_fact_48_parties, source_fact_49_required, source_fact_49_parties, source_fact_57_values;
  else
    with source_rows as materialized (select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_17_present, source_fact_14_values, source_fact_29_exists, source_fact_48_required, source_fact_48_parties, source_fact_49_required, source_fact_49_parties, source_fact_57_values;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    with source_rows as materialized (
      select p.owner, p.reader_person, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys
      from public.graph_nodes p
      where (p.kind = t.from_kind) and (p.id = t.from_id)
      order by p.kind, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_18_present, source_fact_31_exists, source_fact_60_values, source_fact_61_required, source_fact_61_parties, source_fact_62_required, source_fact_62_parties, source_fact_64_values;
  else
    with source_rows as materialized (select p.owner, p.reader_person, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.graph_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_18_present, source_fact_31_exists, source_fact_60_values, source_fact_61_required, source_fact_61_parties, source_fact_62_required, source_fact_62_parties, source_fact_64_values;
  end if;
end if;
end if;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select unnest(source_fact_63_values) as person union all select unnest(source_fact_64_values) as person) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_60_values) as project) copied where project is not null and project <> '' order by project);
  if not (not source_fact_30_exists and not source_fact_31_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_61_parties as parties where source_fact_61_required union all select source_fact_62_parties as parties where source_fact_62_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_61_parties as parties where source_fact_61_required union all select source_fact_62_parties as parties where source_fact_62_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select source_fact_61_parties as parties where source_fact_61_required union all select source_fact_62_parties as parties where source_fact_62_required union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_30_exists and not source_fact_31_exists)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_60_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_46_exists union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_61_parties as parties where source_fact_61_required union all select source_fact_62_parties as parties where source_fact_62_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_46_exists union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_61_parties as parties where source_fact_61_required union all select source_fact_62_parties as parties where source_fact_62_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_46_exists union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_61_parties as parties where source_fact_61_required union all select source_fact_62_parties as parties where source_fact_62_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_50_values) as person union all select unnest(source_fact_51_values) as person union all select unnest(source_fact_52_values) as person union all select unnest(source_fact_53_values) as person union all select unnest(source_fact_54_values) as person union all select unnest(source_fact_55_values) as person union all select unnest(source_fact_56_values) as person union all select unnest(source_fact_57_values) as person union all select unnest(t.copied_reader_people) as person union all select person from (select unnest(source_fact_63_values) as person union all select unnest(source_fact_64_values) as person) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_58_project)::text as project, (source_fact_58_owner)::text as owner, (source_fact_58_parties)::text[] as parties where source_fact_58_present union all select 1 as place, (source_fact_59_project)::text as project, (source_fact_59_owner)::text as owner, (source_fact_59_parties)::text[] as parties where source_fact_59_present union all select 2 as place, (source_fact_65_project)::text as project, (source_fact_65_owner)::text as owner, (source_fact_65_parties)::text[] as parties where source_fact_65_present union all select 3 as place, (null::text)::text as project, (case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_30_exists and not source_fact_31_exists)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_46_exists union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_46_exists union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_46_exists union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_50_values) as person union all select unnest(source_fact_51_values) as person union all select unnest(source_fact_52_values) as person union all select unnest(source_fact_53_values) as person union all select unnest(source_fact_54_values) as person union all select unnest(source_fact_55_values) as person union all select unnest(source_fact_56_values) as person union all select unnest(source_fact_57_values) as person union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_58_project)::text as project, (source_fact_58_owner)::text as owner, (source_fact_58_parties)::text[] as parties where source_fact_58_present union all select 1 as place, (source_fact_59_project)::text as project, (source_fact_59_owner)::text as owner, (source_fact_59_parties)::text[] as parties where source_fact_59_present union all select 2 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 3 as place, (null::text)::text as project, (case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.graph_tuples_row_security_stamp() from public;
create or replace function public.message_block_refs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare t public.message_block_refs; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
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
source_fact_44_exists boolean := false;
source_fact_45_required boolean := false; source_fact_45_parties text[] := '{}'::text[];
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
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_fact_51_values text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_38_required boolean := false; source_fact_38_parties text[] := '{}'::text[];
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_fact_52_values text[] := '{}'::text[];
source_7_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_fact_33_required boolean := false; source_fact_33_parties text[] := '{}'::text[];
source_fact_49_values text[] := '{}'::text[];
source_8_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_fact_34_required boolean := false; source_fact_34_parties text[] := '{}'::text[];
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_fact_50_values text[] := '{}'::text[];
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
source_fact_48_values text[] := '{}'::text[];
source_fact_56_present boolean := false; source_fact_56_project text; source_fact_56_owner text; source_fact_56_parties text[];
source_13_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];
source_fact_41_required boolean := false; source_fact_41_parties text[] := '{}'::text[];
source_fact_53_values text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_42_required boolean := false; source_fact_42_parties text[] := '{}'::text[];
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];
source_fact_54_values text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_46_required boolean := false; source_fact_46_parties text[] := '{}'::text[];
source_fact_47_required boolean := false; source_fact_47_parties text[] := '{}'::text[];
source_fact_55_values text[] := '{}'::text[];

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
if (t.to_kind = 'project') then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_12_values, source_fact_27_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_15_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key
      from public.agent_sessions p
      where (p.id = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_2_present, source_fact_13_values, source_fact_28_exists, source_fact_44_exists, source_fact_45_required, source_fact_45_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_13_values, source_fact_28_exists, source_fact_44_exists, source_fact_45_required, source_fact_45_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where ((p.ref_key = t.to_id or p.id::text = t.to_id))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_3_present, source_fact_1_values, source_fact_16_exists, source_fact_30_required, source_fact_30_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_values, source_fact_16_exists, source_fact_30_required, source_fact_30_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where (p.ref_key = split_part(t.to_id, '#', 1))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_4_present, source_fact_2_values, source_fact_17_exists, source_fact_31_required, source_fact_31_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_2_values, source_fact_17_exists, source_fact_31_required, source_fact_31_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_5_present, source_fact_5_values, source_fact_20_exists, source_fact_36_required, source_fact_36_parties, source_fact_37_required, source_fact_37_parties, source_fact_51_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_5_present, source_fact_5_values, source_fact_20_exists, source_fact_36_required, source_fact_36_parties, source_fact_37_required, source_fact_37_parties, source_fact_51_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_6_present, source_fact_6_values, source_fact_21_exists, source_fact_38_required, source_fact_38_parties, source_fact_39_required, source_fact_39_parties, source_fact_52_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_6_present, source_fact_6_values, source_fact_21_exists, source_fact_38_required, source_fact_38_parties, source_fact_39_required, source_fact_39_parties, source_fact_52_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = t.to_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_7_present, source_fact_3_values, source_fact_18_exists, source_fact_32_required, source_fact_32_parties, source_fact_33_required, source_fact_33_parties, source_fact_49_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_7_present, source_fact_3_values, source_fact_18_exists, source_fact_32_required, source_fact_32_parties, source_fact_33_required, source_fact_33_parties, source_fact_49_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_8_present, source_fact_4_values, source_fact_19_exists, source_fact_34_required, source_fact_34_parties, source_fact_35_required, source_fact_35_parties, source_fact_50_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_8_present, source_fact_4_values, source_fact_19_exists, source_fact_34_required, source_fact_34_parties, source_fact_35_required, source_fact_35_parties, source_fact_50_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key, p.target_project_keys
      from public.check_results p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null)
      into source_9_present, source_fact_9_values, source_fact_24_exists;
  else
    with source_rows as materialized (select p.project_key, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null) into source_9_present, source_fact_9_values, source_fact_24_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.components p
      where (p.project_key || '/' || p.id = t.to_id)
      order by p.project_key, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null)
      into source_10_present, source_fact_10_values, source_fact_25_exists;
  else
    with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_10_present, source_fact_10_values, source_fact_25_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.handoffs p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null)
      into source_11_present, source_fact_11_values, source_fact_26_exists;
  else
    with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_11_values, source_fact_26_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.messages p
      where (p.id = t.message_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_56.present, false), source_home_56.project, source_home_56.owner, source_home_56.parties
      into source_12_present, source_fact_48_values, source_fact_56_present, source_fact_56_project, source_fact_56_owner, source_fact_56_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_56 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.messages p where (p.id = t.message_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_56.present, false), source_home_56.project, source_home_56.owner, source_home_56.parties into source_12_present, source_fact_48_values, source_fact_56_present, source_fact_56_project, source_fact_56_owner, source_fact_56_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_56 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = t.to_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_13_present, source_fact_7_values, source_fact_22_exists, source_fact_40_required, source_fact_40_parties, source_fact_41_required, source_fact_41_parties, source_fact_53_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_13_present, source_fact_7_values, source_fact_22_exists, source_fact_40_required, source_fact_40_parties, source_fact_41_required, source_fact_41_parties, source_fact_53_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_14_present, source_fact_8_values, source_fact_23_exists, source_fact_42_required, source_fact_42_parties, source_fact_43_required, source_fact_43_parties, source_fact_54_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_14_present, source_fact_8_values, source_fact_23_exists, source_fact_42_required, source_fact_42_parties, source_fact_43_required, source_fact_43_parties, source_fact_54_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys
      from public.graph_nodes p
      where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id)
      order by p.kind, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_15_present, source_fact_14_values, source_fact_29_exists, source_fact_46_required, source_fact_46_parties, source_fact_47_required, source_fact_47_parties, source_fact_55_values;
  else
    with source_rows as materialized (select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_15_present, source_fact_14_values, source_fact_29_exists, source_fact_46_required, source_fact_46_parties, source_fact_47_required, source_fact_47_parties, source_fact_55_values;
  end if;
end if;
end if;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_48_values) as person union all select unnest(source_fact_49_values) as person union all select unnest(source_fact_50_values) as person union all select unnest(source_fact_51_values) as person union all select unnest(source_fact_52_values) as person union all select unnest(source_fact_53_values) as person union all select unnest(source_fact_54_values) as person union all select unnest(source_fact_55_values) as person union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_56_project)::text as project, (source_fact_56_owner)::text as owner, (source_fact_56_parties)::text[] as parties where source_fact_56_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_44_exists union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_48_values) as person union all select unnest(source_fact_49_values) as person union all select unnest(source_fact_50_values) as person union all select unnest(source_fact_51_values) as person union all select unnest(source_fact_52_values) as person union all select unnest(source_fact_53_values) as person union all select unnest(source_fact_54_values) as person union all select unnest(source_fact_55_values) as person union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_56_project)::text as project, (source_fact_56_owner)::text as owner, (source_fact_56_parties)::text[] as parties where source_fact_56_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_key := k.key_target_project_key;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.message_block_refs_row_security_stamp() from public;
create or replace function public.refs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare t public.refs; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_81_present boolean := false; source_fact_81_project text; source_fact_81_owner text; source_fact_81_parties text[];
source_1_present boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_2_present boolean := false;
source_fact_69_present boolean := false; source_fact_69_project text; source_fact_69_owner text; source_fact_69_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_15_exists boolean := false;
source_4_present boolean := false;
source_fact_82_present boolean := false; source_fact_82_project text; source_fact_82_owner text; source_fact_82_parties text[];
source_5_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_fact_51_exists boolean := false;
source_fact_52_required boolean := false; source_fact_52_parties text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_70_present boolean := false; source_fact_70_project text; source_fact_70_owner text; source_fact_70_parties text[];
source_7_present boolean := false;
source_fact_71_present boolean := false; source_fact_71_project text; source_fact_71_owner text; source_fact_71_parties text[];
source_8_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_16_exists boolean := false;
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_9_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_17_exists boolean := false;
source_fact_38_required boolean := false; source_fact_38_parties text[] := '{}'::text[];
source_10_present boolean := false;
source_fact_32_exists boolean := false;
source_fact_57_values text[] := '{}'::text[];
source_fact_74_present boolean := false; source_fact_74_project text; source_fact_74_owner text; source_fact_74_parties text[];
source_11_present boolean := false;
source_fact_33_exists boolean := false;
source_fact_58_values text[] := '{}'::text[];
source_fact_75_present boolean := false; source_fact_75_project text; source_fact_75_owner text; source_fact_75_parties text[];
source_12_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];
source_fact_44_required boolean := false; source_fact_44_parties text[] := '{}'::text[];
source_fact_64_values text[] := '{}'::text[];
source_13_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_45_required boolean := false; source_fact_45_parties text[] := '{}'::text[];
source_fact_46_required boolean := false; source_fact_46_parties text[] := '{}'::text[];
source_fact_65_values text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_30_exists boolean := false;
source_fact_55_values text[] := '{}'::text[];
source_fact_72_present boolean := false; source_fact_72_project text; source_fact_72_owner text; source_fact_72_parties text[];
source_15_present boolean := false;
source_fact_31_exists boolean := false;
source_fact_56_values text[] := '{}'::text[];
source_fact_73_present boolean := false; source_fact_73_project text; source_fact_73_owner text; source_fact_73_parties text[];
source_16_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];
source_fact_62_values text[] := '{}'::text[];
source_17_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_fact_41_required boolean := false; source_fact_41_parties text[] := '{}'::text[];
source_fact_42_required boolean := false; source_fact_42_parties text[] := '{}'::text[];
source_fact_63_values text[] := '{}'::text[];
source_18_present boolean := false;
source_fact_78_present boolean := false; source_fact_78_project text; source_fact_78_owner text; source_fact_78_parties text[];
source_19_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_20_present boolean := false;
source_fact_79_present boolean := false; source_fact_79_project text; source_fact_79_owner text; source_fact_79_parties text[];
source_21_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_22_present boolean := false;
source_fact_80_present boolean := false; source_fact_80_project text; source_fact_80_owner text; source_fact_80_parties text[];
source_23_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_24_present boolean := false;
source_fact_34_exists boolean := false;
source_fact_59_values text[] := '{}'::text[];
source_fact_76_present boolean := false; source_fact_76_project text; source_fact_76_owner text; source_fact_76_parties text[];
source_25_present boolean := false;
source_fact_35_exists boolean := false;
source_fact_60_values text[] := '{}'::text[];
source_fact_77_present boolean := false; source_fact_77_project text; source_fact_77_owner text; source_fact_77_parties text[];
source_26_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_47_required boolean := false; source_fact_47_parties text[] := '{}'::text[];
source_fact_48_required boolean := false; source_fact_48_parties text[] := '{}'::text[];
source_fact_66_values text[] := '{}'::text[];
source_27_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_49_required boolean := false; source_fact_49_parties text[] := '{}'::text[];
source_fact_50_required boolean := false; source_fact_50_parties text[] := '{}'::text[];
source_fact_67_values text[] := '{}'::text[];
source_28_present boolean := false;
source_fact_36_exists boolean := false;
source_fact_61_values text[] := '{}'::text[];
source_fact_83_present boolean := false; source_fact_83_project text; source_fact_83_owner text; source_fact_83_parties text[];
source_29_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_53_required boolean := false; source_fact_53_parties text[] := '{}'::text[];
source_fact_54_required boolean := false; source_fact_54_parties text[] := '{}'::text[];
source_fact_68_values text[] := '{}'::text[];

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
if (t.from_kind = 'project') then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.from_id) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_81.present, false), source_home_81.project, source_home_81.owner, source_home_81.parties into source_0_present, source_fact_81_present, source_fact_81_project, source_fact_81_owner, source_fact_81_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_81 on true;
end if;
end if;
if true then
if (t.to_kind = 'project') then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_1_present, source_fact_12_values, source_fact_27_exists;
end if;
end if;
if true then
if (t.from_kind = 'issue') then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.from_id) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_69.present, false), source_home_69.project, source_home_69.owner, source_home_69.parties into source_2_present, source_fact_69_present, source_fact_69_project, source_fact_69_owner, source_fact_69_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_69 on true;
end if;
end if;
if true then
if (t.to_kind = 'issue') then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_3_present, source_fact_0_values, source_fact_15_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind = 'session') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key
      from public.agent_sessions p
      where (p.id = t.from_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), coalesce(source_home_82.present, false), source_home_82.project, source_home_82.owner, source_home_82.parties
      into source_4_present, source_fact_82_present, source_fact_82_project, source_fact_82_owner, source_fact_82_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_82 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.from_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_82.present, false), source_home_82.project, source_home_82.owner, source_home_82.parties into source_4_present, source_fact_82_present, source_fact_82_project, source_fact_82_owner, source_fact_82_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_82 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key
      from public.agent_sessions p
      where (p.id = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_5_present, source_fact_13_values, source_fact_28_exists, source_fact_51_exists, source_fact_52_required, source_fact_52_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_5_present, source_fact_13_values, source_fact_28_exists, source_fact_51_exists, source_fact_52_required, source_fact_52_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where ((p.ref_key = t.from_id or p.id::text = t.from_id))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), coalesce(source_home_70.present, false), source_home_70.project, source_home_70.owner, source_home_70.parties
      into source_6_present, source_fact_70_present, source_fact_70_project, source_fact_70_owner, source_fact_70_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_70 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.from_id or p.id::text = t.from_id)) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_70.present, false), source_home_70.project, source_home_70.owner, source_home_70.parties into source_6_present, source_fact_70_present, source_fact_70_project, source_fact_70_owner, source_fact_70_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_70 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where (p.ref_key = split_part(t.from_id, '#', 1))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), coalesce(source_home_71.present, false), source_home_71.project, source_home_71.owner, source_home_71.parties
      into source_7_present, source_fact_71_present, source_fact_71_project, source_fact_71_owner, source_fact_71_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_71 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.from_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_71.present, false), source_home_71.project, source_home_71.owner, source_home_71.parties into source_7_present, source_fact_71_present, source_fact_71_project, source_fact_71_owner, source_fact_71_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_71 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where ((p.ref_key = t.to_id or p.id::text = t.to_id))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_8_present, source_fact_1_values, source_fact_16_exists, source_fact_37_required, source_fact_37_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_8_present, source_fact_1_values, source_fact_16_exists, source_fact_37_required, source_fact_37_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where (p.ref_key = split_part(t.to_id, '#', 1))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_9_present, source_fact_2_values, source_fact_17_exists, source_fact_38_required, source_fact_38_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_9_present, source_fact_2_values, source_fact_17_exists, source_fact_38_required, source_fact_38_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind = 'ask') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = t.from_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_74.present, false), source_home_74.project, source_home_74.owner, source_home_74.parties
      into source_10_present, source_fact_32_exists, source_fact_57_values, source_fact_74_present, source_fact_74_project, source_fact_74_owner, source_fact_74_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_74 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = t.from_id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_74.present, false), source_home_74.project, source_home_74.owner, source_home_74.parties into source_10_present, source_fact_32_exists, source_fact_57_values, source_fact_74_present, source_fact_74_project, source_fact_74_owner, source_fact_74_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_74 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_75.present, false), source_home_75.project, source_home_75.owner, source_home_75.parties
      into source_11_present, source_fact_33_exists, source_fact_58_values, source_fact_75_present, source_fact_75_project, source_fact_75_owner, source_fact_75_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_75 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_75.present, false), source_home_75.project, source_home_75.owner, source_home_75.parties into source_11_present, source_fact_33_exists, source_fact_58_values, source_fact_75_present, source_fact_75_project, source_fact_75_owner, source_fact_75_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_75 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_12_present, source_fact_5_values, source_fact_20_exists, source_fact_43_required, source_fact_43_parties, source_fact_44_required, source_fact_44_parties, source_fact_64_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_12_present, source_fact_5_values, source_fact_20_exists, source_fact_43_required, source_fact_43_parties, source_fact_44_required, source_fact_44_parties, source_fact_64_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_13_present, source_fact_6_values, source_fact_21_exists, source_fact_45_required, source_fact_45_parties, source_fact_46_required, source_fact_46_parties, source_fact_65_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_13_present, source_fact_6_values, source_fact_21_exists, source_fact_45_required, source_fact_45_parties, source_fact_46_required, source_fact_46_parties, source_fact_65_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind = 'comment') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = t.from_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_72.present, false), source_home_72.project, source_home_72.owner, source_home_72.parties
      into source_14_present, source_fact_30_exists, source_fact_55_values, source_fact_72_present, source_fact_72_project, source_fact_72_owner, source_fact_72_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_72 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = t.from_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_72.present, false), source_home_72.project, source_home_72.owner, source_home_72.parties into source_14_present, source_fact_30_exists, source_fact_55_values, source_fact_72_present, source_fact_72_project, source_fact_72_owner, source_fact_72_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_72 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_73.present, false), source_home_73.project, source_home_73.owner, source_home_73.parties
      into source_15_present, source_fact_31_exists, source_fact_56_values, source_fact_73_present, source_fact_73_project, source_fact_73_owner, source_fact_73_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_73 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_73.present, false), source_home_73.project, source_home_73.owner, source_home_73.parties into source_15_present, source_fact_31_exists, source_fact_56_values, source_fact_73_present, source_fact_73_project, source_fact_73_owner, source_fact_73_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_73 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = t.to_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_16_present, source_fact_3_values, source_fact_18_exists, source_fact_39_required, source_fact_39_parties, source_fact_40_required, source_fact_40_parties, source_fact_62_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_16_present, source_fact_3_values, source_fact_18_exists, source_fact_39_required, source_fact_39_parties, source_fact_40_required, source_fact_40_parties, source_fact_62_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_17_present, source_fact_4_values, source_fact_19_exists, source_fact_41_required, source_fact_41_parties, source_fact_42_required, source_fact_42_parties, source_fact_63_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_17_present, source_fact_4_values, source_fact_19_exists, source_fact_41_required, source_fact_41_parties, source_fact_42_required, source_fact_42_parties, source_fact_63_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind = 'result') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.check_results p
      where (p.id::text = t.from_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), coalesce(source_home_78.present, false), source_home_78.project, source_home_78.owner, source_home_78.parties
      into source_18_present, source_fact_78_present, source_fact_78_project, source_fact_78_owner, source_fact_78_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_78 on true;
  else
    with source_rows as materialized (select p.project_key from public.check_results p where (p.id::text = t.from_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_78.present, false), source_home_78.project, source_home_78.owner, source_home_78.parties into source_18_present, source_fact_78_present, source_fact_78_project, source_fact_78_owner, source_fact_78_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_78 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key, p.target_project_keys
      from public.check_results p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null)
      into source_19_present, source_fact_9_values, source_fact_24_exists;
  else
    with source_rows as materialized (select p.project_key, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null) into source_19_present, source_fact_9_values, source_fact_24_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.components p
      where (p.project_key || '/' || p.id = t.from_id)
      order by p.project_key, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), coalesce(source_home_79.present, false), source_home_79.project, source_home_79.owner, source_home_79.parties
      into source_20_present, source_fact_79_present, source_fact_79_project, source_fact_79_owner, source_fact_79_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_79 on true;
  else
    with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.from_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_79.present, false), source_home_79.project, source_home_79.owner, source_home_79.parties into source_20_present, source_fact_79_present, source_fact_79_project, source_fact_79_owner, source_fact_79_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_79 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.components p
      where (p.project_key || '/' || p.id = t.to_id)
      order by p.project_key, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null)
      into source_21_present, source_fact_10_values, source_fact_25_exists;
  else
    with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_21_present, source_fact_10_values, source_fact_25_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind = 'handoff') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.handoffs p
      where (p.id::text = t.from_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), coalesce(source_home_80.present, false), source_home_80.project, source_home_80.owner, source_home_80.parties
      into source_22_present, source_fact_80_present, source_fact_80_project, source_fact_80_owner, source_fact_80_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_80 on true;
  else
    with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.from_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_80.present, false), source_home_80.project, source_home_80.owner, source_home_80.parties into source_22_present, source_fact_80_present, source_fact_80_project, source_fact_80_owner, source_fact_80_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_80 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.handoffs p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null)
      into source_23_present, source_fact_11_values, source_fact_26_exists;
  else
    with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_23_present, source_fact_11_values, source_fact_26_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind = 'message') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = t.from_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_76.present, false), source_home_76.project, source_home_76.owner, source_home_76.parties
      into source_24_present, source_fact_34_exists, source_fact_59_values, source_fact_76_present, source_fact_76_project, source_fact_76_owner, source_fact_76_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_76 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = t.from_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_76.present, false), source_home_76.project, source_home_76.owner, source_home_76.parties into source_24_present, source_fact_34_exists, source_fact_59_values, source_fact_76_present, source_fact_76_project, source_fact_76_owner, source_fact_76_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_76 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.from_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_77.present, false), source_home_77.project, source_home_77.owner, source_home_77.parties
      into source_25_present, source_fact_35_exists, source_fact_60_values, source_fact_77_present, source_fact_77_project, source_fact_77_owner, source_fact_77_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_77 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_77.present, false), source_home_77.project, source_home_77.owner, source_home_77.parties into source_25_present, source_fact_35_exists, source_fact_60_values, source_fact_77_present, source_fact_77_project, source_fact_77_owner, source_fact_77_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_77 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = t.to_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_26_present, source_fact_7_values, source_fact_22_exists, source_fact_47_required, source_fact_47_parties, source_fact_48_required, source_fact_48_parties, source_fact_66_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_26_present, source_fact_7_values, source_fact_22_exists, source_fact_47_required, source_fact_47_parties, source_fact_48_required, source_fact_48_parties, source_fact_66_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_27_present, source_fact_8_values, source_fact_23_exists, source_fact_49_required, source_fact_49_parties, source_fact_50_required, source_fact_50_parties, source_fact_67_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_27_present, source_fact_8_values, source_fact_23_exists, source_fact_49_required, source_fact_49_parties, source_fact_50_required, source_fact_50_parties, source_fact_67_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    with source_rows as materialized (
      select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys
      from public.graph_nodes p
      where (p.kind = case t.from_kind when 'lens_block' then 'block' else t.from_kind end) and (p.id = t.from_id)
      order by p.kind, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_83.present, false), source_home_83.project, source_home_83.owner, source_home_83.parties
      into source_28_present, source_fact_36_exists, source_fact_61_values, source_fact_83_present, source_fact_83_project, source_fact_83_owner, source_fact_83_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.subject_parties)::text[] as parties from source_rows p order by project limit 1) source_home_83 on true;
  else
    with source_rows as materialized (select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = case t.from_kind when 'lens_block' then 'block' else t.from_kind end) and (p.id = t.from_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_83.present, false), source_home_83.project, source_home_83.owner, source_home_83.parties into source_28_present, source_fact_36_exists, source_fact_61_values, source_fact_83_present, source_fact_83_project, source_fact_83_owner, source_fact_83_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.subject_parties)::text[] as parties from source_rows p order by project limit 1) source_home_83 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys
      from public.graph_nodes p
      where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id)
      order by p.kind, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_29_present, source_fact_14_values, source_fact_29_exists, source_fact_53_required, source_fact_53_parties, source_fact_54_required, source_fact_54_parties, source_fact_68_values;
  else
    with source_rows as materialized (select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_29_present, source_fact_14_values, source_fact_29_exists, source_fact_53_required, source_fact_53_parties, source_fact_54_required, source_fact_54_parties, source_fact_68_values;
  end if;
end if;
end if;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_36_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_51_exists union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_51_exists union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_51_exists union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_55_values) as person union all select unnest(source_fact_56_values) as person union all select unnest(source_fact_57_values) as person union all select unnest(source_fact_58_values) as person union all select unnest(source_fact_59_values) as person union all select unnest(source_fact_60_values) as person union all select unnest(source_fact_61_values) as person union all select unnest(source_fact_62_values) as person union all select unnest(source_fact_63_values) as person union all select unnest(source_fact_64_values) as person union all select unnest(source_fact_65_values) as person union all select unnest(source_fact_66_values) as person union all select unnest(source_fact_67_values) as person union all select unnest(source_fact_68_values) as person union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_69_project)::text as project, (source_fact_69_owner)::text as owner, (source_fact_69_parties)::text[] as parties where source_fact_69_present union all select 1 as place, (source_fact_70_project)::text as project, (source_fact_70_owner)::text as owner, (source_fact_70_parties)::text[] as parties where source_fact_70_present union all select 2 as place, (source_fact_71_project)::text as project, (source_fact_71_owner)::text as owner, (source_fact_71_parties)::text[] as parties where source_fact_71_present union all select 3 as place, (source_fact_72_project)::text as project, (source_fact_72_owner)::text as owner, (source_fact_72_parties)::text[] as parties where source_fact_72_present union all select 4 as place, (source_fact_73_project)::text as project, (source_fact_73_owner)::text as owner, (source_fact_73_parties)::text[] as parties where source_fact_73_present union all select 5 as place, (source_fact_74_project)::text as project, (source_fact_74_owner)::text as owner, (source_fact_74_parties)::text[] as parties where source_fact_74_present union all select 6 as place, (source_fact_75_project)::text as project, (source_fact_75_owner)::text as owner, (source_fact_75_parties)::text[] as parties where source_fact_75_present union all select 7 as place, (source_fact_76_project)::text as project, (source_fact_76_owner)::text as owner, (source_fact_76_parties)::text[] as parties where source_fact_76_present union all select 8 as place, (source_fact_77_project)::text as project, (source_fact_77_owner)::text as owner, (source_fact_77_parties)::text[] as parties where source_fact_77_present union all select 9 as place, (source_fact_78_project)::text as project, (source_fact_78_owner)::text as owner, (source_fact_78_parties)::text[] as parties where source_fact_78_present union all select 10 as place, (source_fact_79_project)::text as project, (source_fact_79_owner)::text as owner, (source_fact_79_parties)::text[] as parties where source_fact_79_present union all select 11 as place, (source_fact_80_project)::text as project, (source_fact_80_owner)::text as owner, (source_fact_80_parties)::text[] as parties where source_fact_80_present union all select 12 as place, (source_fact_81_project)::text as project, (source_fact_81_owner)::text as owner, (source_fact_81_parties)::text[] as parties where source_fact_81_present union all select 13 as place, (source_fact_82_project)::text as project, (source_fact_82_owner)::text as owner, (source_fact_82_parties)::text[] as parties where source_fact_82_present union all select 14 as place, (source_fact_83_project)::text as project, (source_fact_83_owner)::text as owner, (source_fact_83_parties)::text[] as parties where source_fact_83_present union all select 15 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_36_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_51_exists union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_51_exists union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_51_exists union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select source_fact_54_parties as parties where source_fact_54_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_55_values) as person union all select unnest(source_fact_56_values) as person union all select unnest(source_fact_57_values) as person union all select unnest(source_fact_58_values) as person union all select unnest(source_fact_59_values) as person union all select unnest(source_fact_60_values) as person union all select unnest(source_fact_61_values) as person union all select unnest(source_fact_62_values) as person union all select unnest(source_fact_63_values) as person union all select unnest(source_fact_64_values) as person union all select unnest(source_fact_65_values) as person union all select unnest(source_fact_66_values) as person union all select unnest(source_fact_67_values) as person union all select unnest(source_fact_68_values) as person union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_69_project)::text as project, (source_fact_69_owner)::text as owner, (source_fact_69_parties)::text[] as parties where source_fact_69_present union all select 1 as place, (source_fact_70_project)::text as project, (source_fact_70_owner)::text as owner, (source_fact_70_parties)::text[] as parties where source_fact_70_present union all select 2 as place, (source_fact_71_project)::text as project, (source_fact_71_owner)::text as owner, (source_fact_71_parties)::text[] as parties where source_fact_71_present union all select 3 as place, (source_fact_72_project)::text as project, (source_fact_72_owner)::text as owner, (source_fact_72_parties)::text[] as parties where source_fact_72_present union all select 4 as place, (source_fact_73_project)::text as project, (source_fact_73_owner)::text as owner, (source_fact_73_parties)::text[] as parties where source_fact_73_present union all select 5 as place, (source_fact_74_project)::text as project, (source_fact_74_owner)::text as owner, (source_fact_74_parties)::text[] as parties where source_fact_74_present union all select 6 as place, (source_fact_75_project)::text as project, (source_fact_75_owner)::text as owner, (source_fact_75_parties)::text[] as parties where source_fact_75_present union all select 7 as place, (source_fact_76_project)::text as project, (source_fact_76_owner)::text as owner, (source_fact_76_parties)::text[] as parties where source_fact_76_present union all select 8 as place, (source_fact_77_project)::text as project, (source_fact_77_owner)::text as owner, (source_fact_77_parties)::text[] as parties where source_fact_77_present union all select 9 as place, (source_fact_78_project)::text as project, (source_fact_78_owner)::text as owner, (source_fact_78_parties)::text[] as parties where source_fact_78_present union all select 10 as place, (source_fact_79_project)::text as project, (source_fact_79_owner)::text as owner, (source_fact_79_parties)::text[] as parties where source_fact_79_present union all select 11 as place, (source_fact_80_project)::text as project, (source_fact_80_owner)::text as owner, (source_fact_80_parties)::text[] as parties where source_fact_80_present union all select 12 as place, (source_fact_81_project)::text as project, (source_fact_81_owner)::text as owner, (source_fact_81_parties)::text[] as parties where source_fact_81_present union all select 13 as place, (source_fact_82_project)::text as project, (source_fact_82_owner)::text as owner, (source_fact_82_parties)::text[] as parties where source_fact_82_present union all select 14 as place, (source_fact_83_project)::text as project, (source_fact_83_owner)::text as owner, (source_fact_83_parties)::text[] as parties where source_fact_83_present union all select 15 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.refs_row_security_stamp() from public;
create or replace function public.workflow_tuples_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare t public.workflow_tuples; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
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
source_fact_47_exists boolean := false;
source_fact_48_required boolean := false; source_fact_48_parties text[] := '{}'::text[];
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
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];
source_fact_53_values text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_fact_41_required boolean := false; source_fact_41_parties text[] := '{}'::text[];
source_fact_42_required boolean := false; source_fact_42_parties text[] := '{}'::text[];
source_fact_54_values text[] := '{}'::text[];
source_7_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_fact_51_values text[] := '{}'::text[];
source_8_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_fact_38_required boolean := false; source_fact_38_parties text[] := '{}'::text[];
source_fact_52_values text[] := '{}'::text[];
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
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];
source_fact_44_required boolean := false; source_fact_44_parties text[] := '{}'::text[];
source_fact_55_values text[] := '{}'::text[];
source_13_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_fact_45_required boolean := false; source_fact_45_parties text[] := '{}'::text[];
source_fact_46_required boolean := false; source_fact_46_parties text[] := '{}'::text[];
source_fact_56_values text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_58_present boolean := false; source_fact_58_project text; source_fact_58_owner text; source_fact_58_parties text[];
source_15_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_16_exists boolean := false;
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_16_present boolean := false;
source_fact_15_values text[] := '{}'::text[];
source_fact_31_exists boolean := false;
source_fact_49_required boolean := false; source_fact_49_parties text[] := '{}'::text[];
source_fact_50_required boolean := false; source_fact_50_parties text[] := '{}'::text[];
source_fact_57_values text[] := '{}'::text[];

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
if (t.to_kind = 'project') then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_13_values, source_fact_29_exists;
end if;
end if;
if true then
if (t.to_kind = 'issue') then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_2_values, source_fact_18_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'session') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key
      from public.agent_sessions p
      where (p.id = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_2_present, source_fact_14_values, source_fact_30_exists, source_fact_47_exists, source_fact_48_required, source_fact_48_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_14_values, source_fact_30_exists, source_fact_47_exists, source_fact_48_required, source_fact_48_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where ((p.ref_key = t.to_id or p.id::text = t.to_id))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_3_present, source_fact_3_values, source_fact_19_exists, source_fact_33_required, source_fact_33_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.to_id or p.id::text = t.to_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_3_values, source_fact_19_exists, source_fact_33_required, source_fact_33_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where (p.ref_key = split_part(t.to_id, '#', 1))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_4_present, source_fact_4_values, source_fact_20_exists, source_fact_34_required, source_fact_34_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.to_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_4_values, source_fact_20_exists, source_fact_34_required, source_fact_34_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'ask') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_5_present, source_fact_7_values, source_fact_23_exists, source_fact_39_required, source_fact_39_parties, source_fact_40_required, source_fact_40_parties, source_fact_53_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_5_present, source_fact_7_values, source_fact_23_exists, source_fact_39_required, source_fact_39_parties, source_fact_40_required, source_fact_40_parties, source_fact_53_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_6_present, source_fact_8_values, source_fact_24_exists, source_fact_41_required, source_fact_41_parties, source_fact_42_required, source_fact_42_parties, source_fact_54_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_6_present, source_fact_8_values, source_fact_24_exists, source_fact_41_required, source_fact_41_parties, source_fact_42_required, source_fact_42_parties, source_fact_54_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'comment') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = t.to_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_7_present, source_fact_5_values, source_fact_21_exists, source_fact_35_required, source_fact_35_parties, source_fact_36_required, source_fact_36_parties, source_fact_51_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_7_present, source_fact_5_values, source_fact_21_exists, source_fact_35_required, source_fact_35_parties, source_fact_36_required, source_fact_36_parties, source_fact_51_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_8_present, source_fact_6_values, source_fact_22_exists, source_fact_37_required, source_fact_37_parties, source_fact_38_required, source_fact_38_parties, source_fact_52_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_8_present, source_fact_6_values, source_fact_22_exists, source_fact_37_required, source_fact_37_parties, source_fact_38_required, source_fact_38_parties, source_fact_52_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'result') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key, p.target_project_keys
      from public.check_results p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null)
      into source_9_present, source_fact_11_values, source_fact_27_exists;
  else
    with source_rows as materialized (select p.project_key, p.target_project_keys from public.check_results p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null) into source_9_present, source_fact_11_values, source_fact_27_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.components p
      where (p.project_key || '/' || p.id = t.to_id)
      order by p.project_key, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null)
      into source_10_present, source_fact_12_values, source_fact_28_exists;
  else
    with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.to_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_10_present, source_fact_12_values, source_fact_28_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'handoff') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.handoffs p
      where (p.id::text = t.to_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null)
      into source_11_present, source_fact_1_values, source_fact_17_exists;
  else
    with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.to_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_1_values, source_fact_17_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind = 'message') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = t.to_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_12_present, source_fact_9_values, source_fact_25_exists, source_fact_43_required, source_fact_43_parties, source_fact_44_required, source_fact_44_parties, source_fact_55_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = t.to_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_12_present, source_fact_9_values, source_fact_25_exists, source_fact_43_required, source_fact_43_parties, source_fact_44_required, source_fact_44_parties, source_fact_55_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.to_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_13_present, source_fact_10_values, source_fact_26_exists, source_fact_45_required, source_fact_45_parties, source_fact_46_required, source_fact_46_parties, source_fact_56_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_13_present, source_fact_10_values, source_fact_26_exists, source_fact_45_required, source_fact_45_parties, source_fact_46_required, source_fact_46_parties, source_fact_56_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key
      from public.workflow_nodes p
      where (p.kind = t.from_kind) and (p.id = t.from_id)
      order by p.kind, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), coalesce(source_home_58.present, false), source_home_58.project, source_home_58.owner, source_home_58.parties
      into source_14_present, source_fact_58_present, source_fact_58_project, source_fact_58_owner, source_fact_58_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_58 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key from public.workflow_nodes p where (p.kind = t.from_kind) and (p.id = t.from_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_58.present, false), source_home_58.project, source_home_58.owner, source_home_58.parties into source_14_present, source_fact_58_present, source_fact_58_project, source_fact_58_owner, source_fact_58_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_58 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key
      from public.workflow_nodes p
      where (p.kind = t.to_kind) and (p.id = t.to_id)
      order by p.kind, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_15_present, source_fact_0_values, source_fact_16_exists, source_fact_32_required, source_fact_32_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key from public.workflow_nodes p where (p.kind = t.to_kind) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_15_present, source_fact_0_values, source_fact_16_exists, source_fact_32_required, source_fact_32_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.to_id is distinct from old.to_id or new.to_kind is distinct from old.to_kind) then
    with source_rows as materialized (
      select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys
      from public.graph_nodes p
      where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id)
      order by p.kind, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_16_present, source_fact_15_values, source_fact_31_exists, source_fact_49_required, source_fact_49_parties, source_fact_50_required, source_fact_50_parties, source_fact_57_values;
  else
    with source_rows as materialized (select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end) and (p.id = t.to_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_16_present, source_fact_15_values, source_fact_31_exists, source_fact_49_required, source_fact_49_parties, source_fact_50_required, source_fact_50_parties, source_fact_57_values;
  end if;
end if;
end if;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_17_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_47_exists union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_47_exists union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_47_exists union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_51_values) as person union all select unnest(source_fact_52_values) as person union all select unnest(source_fact_53_values) as person union all select unnest(source_fact_54_values) as person union all select unnest(source_fact_55_values) as person union all select unnest(source_fact_56_values) as person union all select unnest(source_fact_57_values) as person union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_58_project)::text as project, (source_fact_58_owner)::text as owner, (source_fact_58_parties)::text[] as parties where source_fact_58_present union all select 1 as place, (null::text)::text as project, (case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_17_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_47_exists union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_47_exists union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select '{}'::text[] as parties where (t.to_kind = 'session' and t.to_id is not null) and not source_fact_47_exists union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_51_values) as person union all select unnest(source_fact_52_values) as person union all select unnest(source_fact_53_values) as person union all select unnest(source_fact_54_values) as person union all select unnest(source_fact_55_values) as person union all select unnest(source_fact_56_values) as person union all select unnest(source_fact_57_values) as person union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_58_project)::text as project, (source_fact_58_owner)::text as owner, (source_fact_58_parties)::text[] as parties where source_fact_58_present union all select 1 as place, (null::text)::text as project, (case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.who ->> 'kind' when 'session' then 'session:' || (t.who ->> 'id') when 'user' then 'person:' || (t.who ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.workflow_tuples_row_security_stamp() from public;
create or replace function public.write_suggestions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.write_suggestions; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_1_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_31_exists boolean := false;
source_2_present boolean := false;
source_fact_61_present boolean := false; source_fact_61_project text; source_fact_61_owner text; source_fact_61_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_17_exists boolean := false;
source_4_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_5_present boolean := false;
source_fact_15_values text[] := '{}'::text[];
source_fact_32_exists boolean := false;
source_fact_49_exists boolean := false;
source_fact_50_required boolean := false; source_fact_50_parties text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_62_present boolean := false; source_fact_62_project text; source_fact_62_owner text; source_fact_62_parties text[];
source_7_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_8_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_9_present boolean := false;
source_fact_34_exists boolean := false;
source_fact_53_values text[] := '{}'::text[];
source_fact_63_present boolean := false; source_fact_63_project text; source_fact_63_owner text; source_fact_63_parties text[];
source_10_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_fact_41_required boolean := false; source_fact_41_parties text[] := '{}'::text[];
source_fact_42_required boolean := false; source_fact_42_parties text[] := '{}'::text[];
source_fact_56_values text[] := '{}'::text[];
source_11_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];
source_fact_44_required boolean := false; source_fact_44_parties text[] := '{}'::text[];
source_fact_57_values text[] := '{}'::text[];
source_12_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_fact_38_required boolean := false; source_fact_38_parties text[] := '{}'::text[];
source_fact_54_values text[] := '{}'::text[];
source_13_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];
source_fact_55_values text[] := '{}'::text[];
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
source_fact_45_required boolean := false; source_fact_45_parties text[] := '{}'::text[];
source_fact_46_required boolean := false; source_fact_46_parties text[] := '{}'::text[];
source_fact_58_values text[] := '{}'::text[];
source_18_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_fact_47_required boolean := false; source_fact_47_parties text[] := '{}'::text[];
source_fact_48_required boolean := false; source_fact_48_parties text[] := '{}'::text[];
source_fact_59_values text[] := '{}'::text[];
source_19_present boolean := false;
source_fact_16_values text[] := '{}'::text[];
source_fact_33_exists boolean := false;
source_fact_51_required boolean := false; source_fact_51_parties text[] := '{}'::text[];
source_fact_52_required boolean := false; source_fact_52_parties text[] := '{}'::text[];
source_fact_60_values text[] := '{}'::text[];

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
if true then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.suggested_project_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_1_values, source_fact_18_exists;
end if;
end if;
if true then
if (t.suggested_kind = 'project') then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.suggested_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_1_present, source_fact_14_values, source_fact_31_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing) then
if true then
  if tg_op = 'INSERT' or replacing then
    with source_rows as materialized (
      select p.project_key
      from public.issues p
      where (p.key = t.source_issue_key)
      order by p.key
      for key share
    )
    select (select count(*) <> 0 from source_rows), coalesce(source_home_61.present, false), source_home_61.project, source_home_61.owner, source_home_61.parties
      into source_2_present, source_fact_61_present, source_fact_61_project, source_fact_61_owner, source_fact_61_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_61 on true;
  else
    with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.source_issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_61.present, false), source_home_61.project, source_home_61.owner, source_home_61.parties into source_2_present, source_fact_61_present, source_fact_61_project, source_fact_61_owner, source_fact_61_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_61 on true;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.source_issue_key is not null) and not source_2_present then
  raise exception 'the named parent of write_suggestions is missing' using errcode = 'foreign_key_violation';
end if;
if (true) or (tg_op = 'INSERT' or replacing) then
if true then
  if tg_op = 'INSERT' or replacing then
    with source_rows as materialized (
      select p.project_key
      from public.issues p
      where (p.key = t.suggested_issue_key)
      order by p.key
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null)
      into source_3_present, source_fact_0_values, source_fact_17_exists;
  else
    with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.suggested_issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_3_present, source_fact_0_values, source_fact_17_exists;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.suggested_issue_key is not null) and not source_3_present then
  raise exception 'the named parent of write_suggestions is missing' using errcode = 'foreign_key_violation';
end if;
if true then
if (t.suggested_kind = 'issue') then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.suggested_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_4_present, source_fact_2_values, source_fact_19_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'session') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key
      from public.agent_sessions p
      where (p.id = t.suggested_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_5_present, source_fact_15_values, source_fact_32_exists, source_fact_49_exists, source_fact_50_required, source_fact_50_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.suggested_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_5_present, source_fact_15_values, source_fact_32_exists, source_fact_49_exists, source_fact_50_required, source_fact_50_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_artifact_id is distinct from old.source_artifact_id)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_artifact_id is distinct from old.source_artifact_id) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where (p.id = t.source_artifact_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), coalesce(source_home_62.present, false), source_home_62.project, source_home_62.owner, source_home_62.parties
      into source_6_present, source_fact_62_present, source_fact_62_project, source_fact_62_owner, source_fact_62_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_62 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.source_artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_62.present, false), source_home_62.project, source_home_62.owner, source_home_62.parties into source_6_present, source_fact_62_present, source_fact_62_project, source_fact_62_owner, source_fact_62_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_62 on true;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.source_artifact_id is not null) and not source_6_present then
  raise exception 'the named parent of write_suggestions is missing' using errcode = 'foreign_key_violation';
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where ((p.ref_key = t.suggested_id or p.id::text = t.suggested_id))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_7_present, source_fact_3_values, source_fact_20_exists, source_fact_35_required, source_fact_35_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.suggested_id or p.id::text = t.suggested_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_7_present, source_fact_3_values, source_fact_20_exists, source_fact_35_required, source_fact_35_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where (p.ref_key = split_part(t.suggested_id, '#', 1))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person)
      into source_8_present, source_fact_4_values, source_fact_21_exists, source_fact_36_required, source_fact_36_parties;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.suggested_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_8_present, source_fact_4_values, source_fact_21_exists, source_fact_36_required, source_fact_36_parties;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_ask_id is distinct from old.source_ask_id)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_ask_id is distinct from old.source_ask_id) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id = t.source_ask_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_63.present, false), source_home_63.project, source_home_63.owner, source_home_63.parties
      into source_9_present, source_fact_34_exists, source_fact_53_values, source_fact_63_present, source_fact_63_project, source_fact_63_owner, source_fact_63_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_63 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id = t.source_ask_id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_63.present, false), source_home_63.project, source_home_63.owner, source_home_63.parties into source_9_present, source_fact_34_exists, source_fact_53_values, source_fact_63_present, source_fact_63_project, source_fact_63_owner, source_fact_63_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_63 on true;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.source_ask_id is not null) and not source_9_present then
  raise exception 'the named parent of write_suggestions is missing' using errcode = 'foreign_key_violation';
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'ask') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = t.suggested_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_10_present, source_fact_7_values, source_fact_24_exists, source_fact_41_required, source_fact_41_parties, source_fact_42_required, source_fact_42_parties, source_fact_56_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = t.suggested_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_10_present, source_fact_7_values, source_fact_24_exists, source_fact_41_required, source_fact_41_parties, source_fact_42_required, source_fact_42_parties, source_fact_56_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.suggested_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2))
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_11_present, source_fact_8_values, source_fact_25_exists, source_fact_43_required, source_fact_43_parties, source_fact_44_required, source_fact_44_parties, source_fact_57_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_11_present, source_fact_8_values, source_fact_25_exists, source_fact_43_required, source_fact_43_parties, source_fact_44_required, source_fact_44_parties, source_fact_57_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'comment') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = t.suggested_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_12_present, source_fact_5_values, source_fact_22_exists, source_fact_37_required, source_fact_37_parties, source_fact_38_required, source_fact_38_parties, source_fact_54_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = t.suggested_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_12_present, source_fact_5_values, source_fact_22_exists, source_fact_37_required, source_fact_37_parties, source_fact_38_required, source_fact_38_parties, source_fact_54_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.suggested_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.comments p
      where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_13_present, source_fact_6_values, source_fact_23_exists, source_fact_39_required, source_fact_39_parties, source_fact_40_required, source_fact_40_parties, source_fact_55_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.comments p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_13_present, source_fact_6_values, source_fact_23_exists, source_fact_39_required, source_fact_39_parties, source_fact_40_required, source_fact_40_parties, source_fact_55_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'result') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    with source_rows as materialized (
      select p.project_key, p.target_project_keys
      from public.check_results p
      where (p.id::text = t.suggested_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null)
      into source_14_present, source_fact_11_values, source_fact_28_exists;
  else
    with source_rows as materialized (select p.project_key, p.target_project_keys from public.check_results p where (p.id::text = t.suggested_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null) into source_14_present, source_fact_11_values, source_fact_28_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.components p
      where (p.project_key || '/' || p.id = t.suggested_id)
      order by p.project_key, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null)
      into source_15_present, source_fact_12_values, source_fact_29_exists;
  else
    with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.suggested_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_15_present, source_fact_12_values, source_fact_29_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'handoff') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    with source_rows as materialized (
      select p.project_key
      from public.handoffs p
      where (p.id::text = t.suggested_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null)
      into source_16_present, source_fact_13_values, source_fact_30_exists;
  else
    with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.suggested_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_16_present, source_fact_13_values, source_fact_30_exists;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'message') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = t.suggested_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_17_present, source_fact_9_values, source_fact_26_exists, source_fact_45_required, source_fact_45_parties, source_fact_46_required, source_fact_46_parties, source_fact_58_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = t.suggested_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_17_present, source_fact_9_values, source_fact_26_exists, source_fact_45_required, source_fact_45_parties, source_fact_46_required, source_fact_46_parties, source_fact_58_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.suggested_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys
      from public.messages p
      where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2))
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_18_present, source_fact_10_values, source_fact_27_exists, source_fact_47_required, source_fact_47_parties, source_fact_48_required, source_fact_48_parties, source_fact_59_values;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_18_present, source_fact_10_values, source_fact_27_exists, source_fact_47_required, source_fact_47_parties, source_fact_48_required, source_fact_48_parties, source_fact_59_values;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    with source_rows as materialized (
      select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys
      from public.graph_nodes p
      where (p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end) and (p.id = t.suggested_id)
      order by p.kind, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null)
      into source_19_present, source_fact_16_values, source_fact_33_exists, source_fact_51_required, source_fact_51_parties, source_fact_52_required, source_fact_52_parties, source_fact_60_values;
  else
    with source_rows as materialized (select p.owner, p.reader_person, p.subject_parties, p.subject_project, p.target_project_keys from public.graph_nodes p where (p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end) and (p.id = t.suggested_id) order by p.kind, p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.subject_parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_19_present, source_fact_16_values, source_fact_33_exists, source_fact_51_required, source_fact_51_parties, source_fact_52_required, source_fact_52_parties, source_fact_60_values;
  end if;
end if;
end if;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_49_exists union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_49_exists union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_49_exists union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_53_values) as person union all select unnest(source_fact_54_values) as person union all select unnest(source_fact_55_values) as person union all select unnest(source_fact_56_values) as person union all select unnest(source_fact_57_values) as person union all select unnest(source_fact_58_values) as person union all select unnest(source_fact_59_values) as person union all select unnest(source_fact_60_values) as person union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_61_project)::text as project, (source_fact_61_owner)::text as owner, (source_fact_61_parties)::text[] as parties where source_fact_61_present union all select 1 as place, (source_fact_62_project)::text as project, (source_fact_62_owner)::text as owner, (source_fact_62_parties)::text[] as parties where source_fact_62_present union all select 2 as place, (source_fact_63_project)::text as project, (source_fact_63_owner)::text as owner, (source_fact_63_parties)::text[] as parties where source_fact_63_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_49_exists union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_49_exists union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_49_exists union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_53_values) as person union all select unnest(source_fact_54_values) as person union all select unnest(source_fact_55_values) as person union all select unnest(source_fact_56_values) as person union all select unnest(source_fact_57_values) as person union all select unnest(source_fact_58_values) as person union all select unnest(source_fact_59_values) as person union all select unnest(source_fact_60_values) as person union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_61_project)::text as project, (source_fact_61_owner)::text as owner, (source_fact_61_parties)::text[] as parties where source_fact_61_present union all select 1 as place, (source_fact_62_project)::text as project, (source_fact_62_owner)::text as owner, (source_fact_62_parties)::text[] as parties where source_fact_62_present union all select 2 as place, (source_fact_63_project)::text as project, (source_fact_63_owner)::text as owner, (source_fact_63_parties)::text[] as parties where source_fact_63_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.reader_person := k.key_reader_person;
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
  on conflict (session_id) do update set place = 'to', after_kind = null, after_at = null, after_seq = null, done = 0, changed_at = now();
end if;
if tg_op = 'INSERT' then
  perform 1 from public.events t, (select (new).*) p where t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id') order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (new).*) p where t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id');
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'session' and p.id = t.from_id) or (t.to_kind = 'session' and p.id = t.to_id);
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'session' and p.id = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'session' and p.id = t.id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.session_owners t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.session_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'session' and p.id = t.suggested_id;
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
  on conflict (session_id) do update set place = 'to', after_kind = null, after_at = null, after_seq = null, done = 0, changed_at = now();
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
create or replace function public.graph_nodes_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.subject_parties is distinct from old.subject_parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.kind is distinct from old.kind) then return null; end if;
  perform 1 from public.graph_nodes held where held.ctid = new.ctid for update;
  if old.subject_project is null and old.owner is null and (new.subject_project is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'workflow_tuples' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.subject_parties is distinct from old.subject_parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.kind is distinct from old.kind) then
  perform 1 from (select t.* from public.workflow_tuples t, (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end)) t, public.workflow_nodes p where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue' order by p.kind, p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'workflow_tuples' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.subject_parties is distinct from old.subject_parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.kind is distinct from old.kind) then
  perform 1 from (select t.* from public.workflow_tuples t, (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end)) t, public.workflow_nodes p where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue' order by p.kind, p.id for no key update of p;
end if;
end if;
if (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (p.kind = case t.from_kind when 'lens_block' then 'block' else t.from_kind end and p.id = t.from_id and t.from_kind <> 'value' and t.from_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end)) or (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end));
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (p.kind = case t.from_kind when 'lens_block' then 'block' else t.from_kind end and p.id = t.from_id and t.from_kind <> 'value' and t.from_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end)) or (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end));
end if;
if (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where ((t.to_kind <> 'value' and p.kind = t.from_kind and p.id = t.from_id) or (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end))) and not (p.kind = 'session' and exists (select from public.agent_sessions session_row where session_row.id = p.id));
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where ((t.to_kind <> 'value' and p.kind = t.from_kind and p.id = t.from_id) or (p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id and t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end))) and not (p.kind = 'session' and exists (select from public.agent_sessions session_row where session_row.id = p.id));
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end and p.id = t.suggested_id and t.suggested_kind <> 'value' and t.suggested_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end and p.id = t.suggested_id and t.suggested_kind <> 'value' and t.suggested_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end);
end if;
end if;
return null;
end
$$;
revoke all on function public.graph_nodes_row_security_propagate() from public;
