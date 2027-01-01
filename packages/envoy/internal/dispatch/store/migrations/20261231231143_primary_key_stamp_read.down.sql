-- Restores the 72 previous function bodies with plan_cache_mode = force_generic_plan and enable_seqscan = off.
-- This drops no data and changes no trigger. It deletes its version row so the next upgrade applies the migration again.
create or replace function public.answer_agreements_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.answer_agreements%rowtype;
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
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id)) then
if (t.ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id) then
    perform 1 from public.asks p where (p.id = t.ask_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.ask_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.ask_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.artifact_deletions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.artifact_deletions%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.subject_project is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.artifact_retirements_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.artifact_retirements%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.artifact_version_counts_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.artifact_version_counts%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.artifact_version_forms_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.artifact_version_forms%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.version_id is distinct from old.version_id)) then
if (t.version_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.version_id is distinct from old.version_id) then
    perform 1 from public.artifact_versions p where (p.id = t.version_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.artifact_versions p where (p.id = t.version_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.ask_block_state_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.ask_block_state%rowtype;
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
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id)) then
if (t.ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id) then
    perform 1 from public.asks p where (p.id = t.ask_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.ask_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.ask_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.ask_block_texts_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.ask_block_texts%rowtype;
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
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id)) then
if (t.ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id) then
    perform 1 from public.asks p where (p.id = t.ask_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.ask_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.ask_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.ask_blocks_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.ask_blocks%rowtype;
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
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id)) then
if (t.ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id) then
    perform 1 from public.asks p where (p.id = t.ask_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.ask_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.ask_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.ask_followers_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.ask_followers%rowtype;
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
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id)) then
if (t.ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id) then
    perform 1 from public.asks p where (p.id = t.ask_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.ask_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.ask_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.ask_rewrites_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.ask_rewrites%rowtype;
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
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id)) then
if (t.ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id) then
    perform 1 from public.asks p where (p.id = t.ask_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.ask_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.ask_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.asks_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.asks%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];
source_1_present boolean := false;
source_fact_1_present boolean := false; source_fact_1_project text; source_fact_1_owner text; source_fact_1_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id); copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_1.present, false), source_home_1.project, source_home_1.owner, source_home_1.parties into source_1_present, source_fact_1_present, source_fact_1_project, source_fact_1_owner, source_fact_1_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_1 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties where source_fact_1_present union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.issue_key is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.check_result_retractions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.check_result_retractions%rowtype;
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
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.result_id is distinct from old.result_id)) then
if (t.result_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.result_id is distinct from old.result_id) then
    perform 1 from public.check_results p where (p.id = t.result_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id = t.result_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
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
select * into k from (select home.project as key_project_key, case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
create or replace function public.check_results_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.check_results%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_7_present boolean := false; source_fact_7_project text; source_fact_7_owner text; source_fact_7_parties text[];
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_9_values text[] := '{}'::text[];
source_fact_10_required boolean := false; source_fact_10_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_7.present, false), source_home_7.project, source_home_7.owner, source_home_7.parties into source_0_present, source_fact_7_present, source_fact_7_project, source_fact_7_owner, source_fact_7_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_7 on true;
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
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.check_artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_1_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.carried_from is distinct from old.carried_from or new.check_artifact_id is distinct from old.check_artifact_id or new.check_block_id is distinct from old.check_block_id or new.created_at is distinct from old.created_at or new.event_seq is distinct from old.event_seq or new.id is distinct from old.id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.carried_from is not null) and (t.check_artifact_id) is not null and (t.check_block_id) is not null and (t.carried_from) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.carried_from is distinct from old.carried_from or new.check_artifact_id is distinct from old.check_artifact_id or new.check_block_id is distinct from old.check_block_id or new.created_at is distinct from old.created_at or new.event_seq is distinct from old.event_seq or new.id is distinct from old.id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.check_results p where (p.check_artifact_id = t.check_artifact_id) and (p.check_block_id = t.check_block_id) and (p.commit_sha = t.carried_from) and (p.verdict = 'pass') and (coalesce(p.event_seq < t.event_seq, (p.created_at, p.id) < (t.created_at, t.id))) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.check_artifact_id = t.check_artifact_id) and (p.check_block_id = t.check_block_id) and (p.commit_sha = t.carried_from) and (p.verdict = 'pass') and (coalesce(p.event_seq < t.event_seq, (p.created_at, p.id) < (t.created_at, t.id))) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_4_exists, source_fact_5_exists, source_fact_8_values, source_fact_9_values, source_fact_10_required, source_fact_10_parties;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_4_exists and not source_fact_5_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_10_parties as parties where source_fact_10_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_10_parties as parties where source_fact_10_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_10_parties as parties where source_fact_10_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_4_exists and not source_fact_5_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.check_issue_key is not null) and not source_1_present or (t.check_artifact_id is not null) and not source_2_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.check_issue_key is not null) and not source_1_present or (t.check_artifact_id is not null) and not source_2_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.issue_key is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_4_exists and not source_fact_5_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.check_issue_key is not null) and not source_1_present or (t.check_artifact_id is not null) and not source_2_present union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.check_issue_key is not null) and not source_1_present or (t.check_artifact_id is not null) and not source_2_present union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_10_parties as parties where source_fact_10_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_10_parties as parties where source_fact_10_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_10_parties as parties where source_fact_10_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.issue_key is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
select * into k from (select home.project as key_project_key, case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_4_exists and not source_fact_5_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.check_issue_key is not null) and not source_1_present or (t.check_artifact_id is not null) and not source_2_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.check_issue_key is not null) and not source_1_present or (t.check_artifact_id is not null) and not source_2_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.issue_key is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
create or replace function public.check_state_sets_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.check_state_sets%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_3_present boolean := false; source_fact_3_project text; source_fact_3_owner text; source_fact_3_parties text[];
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.issue_key is distinct from old.issue_key or new.check_artifact_id is distinct from old.check_artifact_id); copy_replacing := false; was_unfilled := (old.project_key is null) or old.target_project_key is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties into source_0_present, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.check_artifact_id is distinct from old.check_artifact_id)) then
if (t.check_artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.check_artifact_id is distinct from old.check_artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.check_artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.check_artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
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
select * into k from (select home.project as key_project_key, case when exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.check_artifact_id is not null) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') then '!'::text when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.check_artifact_id is not null) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.issue_key is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.target_project_key := k.key_target_project_key;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
create or replace function public.check_states_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.check_states%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_3_present boolean := false; source_fact_3_project text; source_fact_3_owner text; source_fact_3_parties text[];
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.issue_key is distinct from old.issue_key or new.check_artifact_id is distinct from old.check_artifact_id); copy_replacing := false; was_unfilled := (old.project_key is null) or old.target_project_key is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties into source_0_present, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.check_artifact_id is distinct from old.check_artifact_id)) then
if (t.check_artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.check_artifact_id is distinct from old.check_artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.check_artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.check_artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties;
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
select * into k from (select home.project as key_project_key, case when exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.check_artifact_id is not null) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') then '!'::text when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.check_artifact_id is not null) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.issue_key is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.target_project_key := k.key_target_project_key;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
create or replace function public.comment_block_state_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.comment_block_state%rowtype;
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
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id)) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.comment_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.comment_block_texts_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.comment_block_texts%rowtype;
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
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id)) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.comment_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.comment_blocks_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.comment_blocks%rowtype;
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
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id)) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.comment_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.comment_deliveries_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.comment_deliveries%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
  awaited boolean := false; error_project text;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_1_present boolean := false; source_fact_1_project text; source_fact_1_owner text; source_fact_1_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.comment_id is distinct from old.comment_id); copy_replacing := (new.comment_id is distinct from old.comment_id); was_unfilled := (old.project_key is null) or old.target_project_keys is null or old.project_key = '!'; end if;
t := new;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.comment_id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!'), coalesce(source_home_1.present, false), source_home_1.project, source_home_1.owner, source_home_1.parties into source_0_present, source_fact_0_exists, source_fact_1_present, source_fact_1_project, source_fact_1_owner, source_fact_1_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_1 on true;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select null::text as project where false) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not ((t.comment_id is not null) and not source_0_present)) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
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
if new.error is not null and (was_unfilled or (tg_op = 'INSERT' or new.error is distinct from old.error or new.error_author is distinct from old.error_author)) then
  select coalesce(credential.project, case when held.placed_by_broker then held.project_key end), coalesce(credential.project is null and named.id <> '' and held.project_key is null, false)
  into error_project, awaited from (select (select p.key from public.projects p where p.key = coalesce(case when (tg_op = 'INSERT' or new.error is distinct from old.error or new.error_author is distinct from old.error_author) then public.dispatch_viewer_project() end, new.error_author ->> 'project')) as project) credential
  cross join (select case when new.error_author ->> 'kind' = 'session' then new.error_author ->> 'id' end as id) named left join public.agent_sessions held on held.id = named.id;
  new.copied_project_keys := coalesce((select array_agg(distinct project order by project) from unnest(new.copied_project_keys || array[coalesce(error_project, '')]) project where project is distinct from ''), '{}');
  t := new;
end if;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not ((t.comment_id is not null) and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties where source_fact_1_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not ((t.comment_id is not null) and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties where source_fact_1_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
select * into k from (select home.project as key_project_key, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not ((t.comment_id is not null) and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties  union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
if awaited and current_setting('dispatch.key_fill', true) is distinct from 'comment_deliveries' then
  if not exists (select from public.key_fills fill where fill.table_name = 'comment_deliveries' and fill.started_at is not null) then
    new.target_project_keys := null;
  end if;
end if;
return new;
end
$$;
create or replace function public.comment_fallback_copies_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.comment_fallback_copies%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.comment_id is distinct from old.comment_id); copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id)) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.comment_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.comment_list_marks_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.comment_list_marks%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];
source_1_present boolean := false;
source_fact_1_present boolean := false; source_fact_1_project text; source_fact_1_owner text; source_fact_1_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
t := new;
if true then
if (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_1.present, false), source_home_1.project, source_home_1.owner, source_home_1.parties into source_1_present, source_fact_1_present, source_fact_1_project, source_fact_1_owner, source_fact_1_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_1 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties where source_fact_1_present union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.issue_key is not null) and not source_0_present or (t.artifact_id is not null) and not source_1_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.comment_mentions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.comment_mentions%rowtype;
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
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id)) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.comment_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.comment_thread_follows_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.comment_thread_follows%rowtype;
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
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id)) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.comment_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.comment_watermarks_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.comment_watermarks%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];
source_1_present boolean := false;
source_fact_1_present boolean := false; source_fact_1_project text; source_fact_1_owner text; source_fact_1_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
t := new;
if true then
if (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_1.present, false), source_home_1.project, source_home_1.owner, source_home_1.parties into source_1_present, source_fact_1_present, source_fact_1_project, source_fact_1_owner, source_fact_1_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_1 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties where source_fact_1_present union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.issue_key is not null) and not source_0_present or (t.artifact_id is not null) and not source_1_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.comments_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.comments%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];
source_1_present boolean := false;
source_fact_1_present boolean := false; source_fact_1_project text; source_fact_1_owner text; source_fact_1_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id); copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_1.present, false), source_home_1.project, source_home_1.owner, source_home_1.parties into source_1_present, source_fact_1_present, source_fact_1_project, source_fact_1_owner, source_fact_1_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_1 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties where source_fact_1_present union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.issue_key is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.definitions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.definitions%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
  awaited boolean := false; answer_awaited boolean := false; answer_project text;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_present boolean := false; source_fact_1_project text; source_fact_1_owner text; source_fact_1_parties text[];
source_1_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.artifact_id is distinct from old.artifact_id or new.ask_id is distinct from old.ask_id or new.person is distinct from old.person or new.writer_origin is distinct from old.writer_origin or new.writer_person is distinct from old.writer_person or new.writer_project is distinct from old.writer_project or new.writer_recorded is distinct from old.writer_recorded); copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if tg_op = 'INSERT' or replacing then
  new.writer_origin := null;
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (jsonb_build_object('kind', 'user', 'id', t.person))->>'project';
    new.writer_person := case when (jsonb_build_object('kind', 'user', 'id', t.person))->>'kind' = 'user' then (jsonb_build_object('kind', 'user', 'id', t.person))->>'id' end;
    new.writer_recorded := false;
  end if;
else
  new.writer_origin := old.writer_origin;
end if;
t := new;
if tg_op = 'INSERT' or replacing or was_unfilled or new.writer_project_known is null then
  select * into recorded_writer from public.dispatch_writer_keys((jsonb_build_object('kind', 'user', 'id', t.person))::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), ('person:' || t.person)::text, (null::text)::text, t.writer_origin);
  awaited := recorded_writer.awaited;
end if;
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := recorded_writer.writer_project;
  new.writer_project_known := recorded_writer.writer_project_known;
  new.recipient_project := recorded_writer.recipient_project;
end if;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) and (p.session_id is null) and (p.project_key is not null) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) and (p.session_id is null) and (p.project_key is not null) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_1.present, false), source_home_1.project, source_home_1.owner, source_home_1.parties into source_0_present, source_fact_1_present, source_fact_1_project, source_fact_1_owner, source_fact_1_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_1 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id)) then
if (t.ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id) then
    perform 1 from public.asks p where (p.id = t.ask_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.ask_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_1_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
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
if new.agent_answer is not null and (was_unfilled or (tg_op = 'INSERT' or new.agent_answer is distinct from old.agent_answer)) then
  select coalesce(credential.project, case when held.placed_by_broker then held.project_key end), coalesce(credential.project is null and named.id <> '' and held.project_key is null, false)
  into answer_project, answer_awaited from (select (select p.key from public.projects p where p.key = case when (tg_op = 'INSERT' or new.agent_answer is distinct from old.agent_answer) then public.dispatch_viewer_project() end) as project) credential
  cross join (select new.writer as id) named left join public.agent_sessions held on held.id = named.id;
  new.copied_project_keys := coalesce((select array_agg(distinct project order by project) from unnest(new.copied_project_keys || array[coalesce(answer_project, '')]) project where project is distinct from ''), '{}');
  t := new;
end if;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select '!'::text as project where (t.ask_id is not null) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.ask_id is not null) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties, (case when source_fact_0_project is null and source_fact_0_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_0_project is null and source_fact_0_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_0_present union all select 1 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties, (case when source_fact_1_project is null and source_fact_1_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_1_project is null and source_fact_1_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_1_present union all select 2 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 3 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (false)::boolean as writer_decides, ('parent')::text as writer_origin where (t.ask_id is not null) and not source_1_present union all select 4 as place, (null::text)::text as project, ('person:' || t.person)::text as owner, (array(select distinct person from unnest(array[('person:' || t.person)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
t.subject_project := old.subject_project;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select '!'::text as project where (t.ask_id is not null) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.ask_id is not null) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties, (case when source_fact_0_project is null and source_fact_0_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_0_project is null and source_fact_0_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_0_present union all select 1 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties, (case when source_fact_1_project is null and source_fact_1_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_1_project is null and source_fact_1_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_1_present union all select 2 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 3 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (false)::boolean as writer_decides, ('parent')::text as writer_origin where (t.ask_id is not null) and not source_1_present union all select 4 as place, (null::text)::text as project, ('person:' || t.person)::text as owner, (array(select distinct person from unnest(array[('person:' || t.person)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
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
if awaited and (new.subject_project is null or new.writer_decides) and current_setting('dispatch.key_fill', true) is distinct from 'definitions' then
  if not exists (select from public.key_fills fill where fill.table_name = 'definitions' and fill.started_at is not null) then
    new.subject_project := null;
    new.writer_decides := null;
    new.owner := null;
    new.parties := null;
    if ('person:' || t.person)::text like 'session:_%' then new.writer_origin := 'conversation'; end if;
  end if;
end if;
if answer_awaited and current_setting('dispatch.key_fill', true) is distinct from 'definitions' then
  if not exists (select from public.key_fills fill where fill.table_name = 'definitions' and fill.started_at is not null) then
    new.target_project_keys := null;
  end if;
end if;
return new;
end
$$;
create or replace function public.delivery_intents_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.delivery_intents%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_2_exists boolean := false;
source_fact_4_present boolean := false; source_fact_4_project text; source_fact_4_owner text; source_fact_4_parties text[];
source_1_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_3_exists boolean := false;
source_fact_5_present boolean := false; source_fact_5_project text; source_fact_5_owner text; source_fact_5_parties text[];
source_fact_6_values text[] := '{}'::text[];
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.post_kind is distinct from old.post_kind or new.post_id is distinct from old.post_id); copy_replacing := (new.post_kind is distinct from old.post_kind or new.post_id is distinct from old.post_id); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null or old.project_key = '!'; end if;
t := new;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.post_kind = 'comment') and (t.post_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id = t.post_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.post_id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!'), exists (select from source_rows p where p.project_key is null), coalesce(source_home_4.present, false), source_home_4.project, source_home_4.owner, source_home_4.parties into source_0_present, source_fact_0_exists, source_fact_2_exists, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_4 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.post_kind in ('message', 'broadcast')) and (t.post_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.messages p where (p.id = t.post_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.post_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), coalesce(source_home_5.present, false), source_home_5.project, source_home_5.owner, source_home_5.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_1_exists, source_fact_3_exists, source_fact_5_present, source_fact_5_project, source_fact_5_owner, source_fact_5_parties, source_fact_6_values, source_fact_7_required, source_fact_7_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_5 on true;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_6_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists and not ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present)) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_7_parties as parties where source_fact_7_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_7_parties as parties where source_fact_7_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_7_parties as parties where source_fact_7_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists and not ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 1 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists and not ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 1 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists and not ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) homes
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
create or replace function public.doc_ask_block_authors_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.doc_ask_block_authors%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.doc_checkpoints_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.doc_checkpoints%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null or old.project_key = '!'; end if;
t := new;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or was_unfilled) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or was_unfilled then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.doc_closed_edit_sources_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.doc_closed_edit_sources%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.doc_conditional_edit_queue_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.doc_conditional_edit_queue%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.doc_guarded_ranges_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.doc_guarded_ranges%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.doc_pending_authors_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.doc_pending_authors%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.doc_refused_clients_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.doc_refused_clients%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.doc_retired_clients_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.doc_retired_clients%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.doc_room_state_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.doc_room_state%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner_key is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner_key, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner_key := k.key_owner_key;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.doc_snapshots_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.doc_snapshots%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null or old.project_key = '!'; end if;
t := new;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or was_unfilled) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or was_unfilled then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.doc_updates_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.doc_updates%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null or old.project_key = '!'; end if;
t := new;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or was_unfilled) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or was_unfilled then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.document_block_versions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.document_block_versions%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.document_blocks_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.document_blocks%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.document_edit_notices_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.document_edit_notices%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.document_search_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.document_search%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.artifact_id is distinct from old.artifact_id); copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.file_text_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.file_text%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.going_events_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.going_events%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_13_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_8_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_23_required boolean := false; source_fact_23_parties text[] := '{}'::text[];
source_2_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_3_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_4_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_6_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_21_exists boolean := false;
source_fact_24_required boolean := false; source_fact_24_parties text[] := '{}'::text[];
source_fact_25_required boolean := false; source_fact_25_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_22_required boolean := false; source_fact_22_parties text[] := '{}'::text[];
source_fact_26_present boolean := false; source_fact_26_project text; source_fact_26_owner text; source_fact_26_parties text[];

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
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = (t.data ->> 'id')) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_1_values, source_fact_7_exists, source_fact_13_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.name = 'item') and ((t.data ->> 'kind') = 'document') and ((t.data ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.artifacts p where (p.id::text = (t.data ->> 'id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = (t.data ->> 'id')) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_2_values, source_fact_8_exists, source_fact_14_exists, source_fact_23_required, source_fact_23_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.name = 'item') and ((t.data ->> 'kind') = 'ask') and ((t.data ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.asks p where (p.id::text = (t.data ->> 'id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = (t.data ->> 'id')) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.project_key is null), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!') into source_2_present, source_fact_4_values, source_fact_10_exists, source_fact_16_exists, source_fact_19_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.name = 'item') and ((t.data ->> 'kind') = 'comment') and ((t.data ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.comments p where (p.id::text = (t.data ->> 'id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = (t.data ->> 'id')) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.project_key is null), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!') into source_3_present, source_fact_3_values, source_fact_9_exists, source_fact_15_exists, source_fact_18_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.name = 'item') and ((t.data ->> 'kind') = 'message') and ((t.data ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.messages p where (p.id::text = (t.data ->> 'id')) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = (t.data ->> 'id')) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_5_values, source_fact_6_values, source_fact_11_exists, source_fact_17_exists, source_fact_20_exists, source_fact_21_exists, source_fact_24_required, source_fact_24_parties, source_fact_25_required, source_fact_25_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id)) then
if (t.request_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id) then
    perform 1 from public.going_requests p where (p.id = t.request_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_requests p where (p.id = t.request_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_26.present, false), source_home_26.project, source_home_26.owner, source_home_26.parties into source_5_present, source_fact_0_values, source_fact_12_exists, source_fact_22_required, source_fact_22_parties, source_fact_26_present, source_fact_26_project, source_fact_26_owner, source_fact_26_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_26 on true;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not ((not source_fact_13_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_14_exists and not source_fact_18_exists and not source_fact_15_exists and not source_fact_19_exists and not source_fact_16_exists and not source_fact_20_exists and not source_fact_21_exists) and (t.name <> 'item' or (source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_12_exists and not source_fact_13_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_13_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_14_exists and not source_fact_18_exists and not source_fact_15_exists and not source_fact_19_exists and not source_fact_16_exists and not source_fact_20_exists and not source_fact_21_exists) and (t.name <> 'item' or (source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select '!'::text as project where (true) and not source_5_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not (t.name <> 'item' or (source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select '!'::text as project where (true) and not source_5_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not (t.name <> 'item' or (source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select '!'::text as project where (true) and not source_5_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not (t.name <> 'item' or (source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_22_parties as parties where source_fact_22_required union all select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_22_parties as parties where source_fact_22_required union all select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_22_parties as parties where source_fact_22_required union all select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_26_project)::text as project, (source_fact_26_owner)::text as owner, (source_fact_26_parties)::text[] as parties where source_fact_26_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_5_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_12_exists and not source_fact_13_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_13_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_14_exists and not source_fact_18_exists and not source_fact_15_exists and not source_fact_19_exists and not source_fact_16_exists and not source_fact_20_exists and not source_fact_21_exists) and (t.name <> 'item' or (source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select '!'::text as project where (true) and not source_5_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not (t.name <> 'item' or (source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists))) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select '!'::text as project where (true) and not source_5_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not (t.name <> 'item' or (source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists))) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select '!'::text as project where (true) and not source_5_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not (t.name <> 'item' or (source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists))) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_22_parties as parties where source_fact_22_required union all select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_22_parties as parties where source_fact_22_required union all select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_22_parties as parties where source_fact_22_required union all select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_26_project)::text as project, (source_fact_26_owner)::text as owner, (source_fact_26_parties)::text[] as parties where source_fact_26_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_5_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_12_exists and not source_fact_13_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_13_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_14_exists and not source_fact_18_exists and not source_fact_15_exists and not source_fact_19_exists and not source_fact_16_exists and not source_fact_20_exists and not source_fact_21_exists) and (t.name <> 'item' or (source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select '!'::text as project where (true) and not source_5_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not (t.name <> 'item' or (source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select '!'::text as project where (true) and not source_5_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not (t.name <> 'item' or (source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select '!'::text as project where (true) and not source_5_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not (t.name <> 'item' or (source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_22_parties as parties where source_fact_22_required union all select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_22_parties as parties where source_fact_22_required union all select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_22_parties as parties where source_fact_22_required union all select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_26_project)::text as project, (source_fact_26_owner)::text as owner, (source_fact_26_parties)::text[] as parties where source_fact_26_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_5_present) homes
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
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.shape, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_runs p where (p.id = t.run_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p where p.shape >= 2), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_4.present, false), source_home_4.project, source_home_4.owner, source_home_4.parties into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_exists, source_fact_3_required, source_fact_3_parties, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_4 on true;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select null::text as project where false) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not ((true) and source_fact_2_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((true) and source_fact_2_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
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
create or replace function public.going_request_posts_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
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
source_fact_8_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_2_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;
source_fact_9_exists boolean := false;
source_fact_10_required boolean := false; source_fact_10_parties text[] := '{}'::text[];
source_fact_11_required boolean := false; source_fact_11_parties text[] := '{}'::text[];
source_2_present boolean := false;
source_fact_12_present boolean := false; source_fact_12_project text; source_fact_12_owner text; source_fact_12_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.request_id is distinct from old.request_id or new.comment_id is distinct from old.comment_id or new.message_id is distinct from old.message_id); copy_replacing := (new.comment_id is distinct from old.comment_id or new.message_id is distinct from old.message_id); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
if tg_op = 'UPDATE' and copy_replacing then
  new.copied_project_keys := null;
  new.copied_owner_required := null;
  new.copied_parties := null;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.comment_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!'), exists (select from source_rows p) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_5_exists, source_fact_8_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.message_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.messages p where (p.id = t.message_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.message_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_1_values, source_fact_2_values, source_fact_4_exists, source_fact_6_exists, source_fact_7_exists, source_fact_9_exists, source_fact_10_required, source_fact_10_parties, source_fact_11_required, source_fact_11_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id)) then
if (t.request_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id) then
    perform 1 from public.going_requests p where (p.id = t.request_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.going_requests p where (p.id = t.request_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_12.present, false), source_home_12.project, source_home_12.owner, source_home_12.parties into source_2_present, source_fact_12_present, source_fact_12_project, source_fact_12_owner, source_fact_12_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_12 on true;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not ((not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present)) and ((source_fact_8_exists or source_fact_9_exists))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_4_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present)) and ((source_fact_8_exists or source_fact_9_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select '!'::text as project where (true) and not source_2_present or (t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select '!'::text as project where (true) and not source_2_present or (t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select '!'::text as project where (true) and not source_2_present or (t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_12_project)::text as project, (source_fact_12_owner)::text as owner, (source_fact_12_parties)::text[] as parties where source_fact_12_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_2_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_4_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present)) and ((source_fact_8_exists or source_fact_9_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select '!'::text as project where (true) and not source_2_present or (t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select '!'::text as project where (true) and not source_2_present or (t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select '!'::text as project where (true) and not source_2_present or (t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_12_project)::text as project, (source_fact_12_owner)::text as owner, (source_fact_12_parties)::text[] as parties where source_fact_12_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_2_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_4_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present)) and ((source_fact_8_exists or source_fact_9_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select '!'::text as project where (true) and not source_2_present or (t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select '!'::text as project where (true) and not source_2_present or (t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select '!'::text as project where (true) and not source_2_present or (t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_12_project)::text as project, (source_fact_12_owner)::text as owner, (source_fact_12_parties)::text[] as parties where source_fact_12_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_2_present) homes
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
create or replace function public.going_request_sources_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.going_request_sources%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_14_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_8_exists boolean := false;
source_fact_15_exists boolean := false;
source_2_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_13_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_29_exists boolean := false;
source_fact_30_required boolean := false; source_fact_30_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_26_required boolean := false; source_fact_26_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_23_exists boolean := false;
source_5_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_22_exists boolean := false;
source_6_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_5_values text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_24_exists boolean := false;
source_fact_25_exists boolean := false;
source_fact_27_required boolean := false; source_fact_27_parties text[] := '{}'::text[];
source_fact_28_required boolean := false; source_fact_28_parties text[] := '{}'::text[];
source_7_present boolean := false;
source_fact_31_present boolean := false; source_fact_31_project text; source_fact_31_owner text; source_fact_31_parties text[];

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
t := new;
if true then
if (t.kind = 'project') and (t.item_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.item_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_7_values, source_fact_14_exists, source_fact_21_exists;
end if;
end if;
if true then
if (t.kind = 'issue') and (t.item_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.item_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_8_exists, source_fact_15_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.kind = 'session') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.agent_sessions p where (p.id = t.item_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.item_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is not null), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_6_values, source_fact_13_exists, source_fact_20_exists, source_fact_29_exists, source_fact_30_required, source_fact_30_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.kind = 'document') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.artifacts p where (p.id::text = t.item_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = t.item_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_values, source_fact_9_exists, source_fact_16_exists, source_fact_26_required, source_fact_26_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.kind = 'ask') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.asks p where (p.id::text = t.item_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.item_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.project_key is null), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!') into source_4_present, source_fact_3_values, source_fact_11_exists, source_fact_18_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.kind = 'comment') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.comments p where (p.id::text = t.item_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.item_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.project_key is null), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!') into source_5_present, source_fact_2_values, source_fact_10_exists, source_fact_17_exists, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.kind = 'message') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.messages p where (p.id::text = t.item_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.item_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_6_present, source_fact_4_values, source_fact_5_values, source_fact_12_exists, source_fact_19_exists, source_fact_24_exists, source_fact_25_exists, source_fact_27_required, source_fact_27_parties, source_fact_28_required, source_fact_28_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id)) then
if (t.request_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id) then
    perform 1 from public.going_requests p where (p.id = t.request_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.going_requests p where (p.id = t.request_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_31.present, false), source_home_31.project, source_home_31.owner, source_home_31.parties into source_7_present, source_fact_31_present, source_fact_31_project, source_fact_31_owner, source_fact_31_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_31 on true;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not ((not source_fact_15_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_16_exists and not source_fact_22_exists and not source_fact_17_exists and not source_fact_23_exists and not source_fact_18_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_20_exists and not source_fact_21_exists) and ((source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_30_parties as parties where source_fact_30_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_30_parties as parties where source_fact_30_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_30_parties as parties where source_fact_30_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_15_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_15_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_16_exists and not source_fact_22_exists and not source_fact_17_exists and not source_fact_23_exists and not source_fact_18_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_20_exists and not source_fact_21_exists) and ((source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_29_exists union all select source_fact_30_parties as parties where source_fact_30_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_29_exists union all select source_fact_30_parties as parties where source_fact_30_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_29_exists union all select source_fact_30_parties as parties where source_fact_30_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_31_project)::text as project, (source_fact_31_owner)::text as owner, (source_fact_31_parties)::text[] as parties where source_fact_31_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_7_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_15_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_15_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_16_exists and not source_fact_22_exists and not source_fact_17_exists and not source_fact_23_exists and not source_fact_18_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_20_exists and not source_fact_21_exists) and ((source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists))) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists))) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists))) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_29_exists union all select source_fact_30_parties as parties where source_fact_30_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_30_parties as parties where source_fact_30_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_29_exists union all select source_fact_30_parties as parties where source_fact_30_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_30_parties as parties where source_fact_30_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_29_exists union all select source_fact_30_parties as parties where source_fact_30_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_30_parties as parties where source_fact_30_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_31_project)::text as project, (source_fact_31_owner)::text as owner, (source_fact_31_parties)::text[] as parties where source_fact_31_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_7_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_15_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_15_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_16_exists and not source_fact_22_exists and not source_fact_17_exists and not source_fact_23_exists and not source_fact_18_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_20_exists and not source_fact_21_exists) and ((source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_29_exists union all select source_fact_30_parties as parties where source_fact_30_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_29_exists union all select source_fact_30_parties as parties where source_fact_30_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_29_exists union all select source_fact_30_parties as parties where source_fact_30_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_31_project)::text as project, (source_fact_31_owner)::text as owner, (source_fact_31_parties)::text[] as parties where source_fact_31_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_7_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
if new.kind = 'issue' and (was_unfilled or copy_replacing or copy_pending) and new.target_project_keys is not null
  and (exists (select from public.issues held where held.key = new.item_id and held.claimed_by ->> 'kind' = 'session')
    or tg_op = 'UPDATE' and not copy_replacing and old.target_project_keys is null and old.copied_project_keys is not null)
  and not exists (select from public.going_request_sources agent where agent.request_id = new.request_id and agent.kind = 'session') then
  new.target_project_keys := null;
end if;
return new;
end
$$;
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
source_fact_5_required boolean := false; source_fact_5_parties text[] := '{}'::text[];
source_fact_6_present boolean := false; source_fact_6_project text; source_fact_6_owner text; source_fact_6_parties text[];
source_1_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_3_exists boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_8_values text[] := '{}'::text[];
source_fact_9_required boolean := false; source_fact_9_parties text[] := '{}'::text[];
source_fact_10_required boolean := false; source_fact_10_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.run_id is distinct from old.run_id)) then
if (t.run_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.run_id is distinct from old.run_id) then
    perform 1 from public.going_runs p where (p.id = t.run_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.shape, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_runs p where (p.id = t.run_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p where p.shape >= 2), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_6.present, false), source_home_6.project, source_home_6.owner, source_home_6.parties into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_4_exists, source_fact_5_required, source_fact_5_parties, source_fact_6_present, source_fact_6_project, source_fact_6_owner, source_fact_6_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_6 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name or new.run_id is distinct from old.run_id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.name = 'plan') and (t.run_id) is not null and (t.data ->> 'plan') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name or new.run_id is distinct from old.run_id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.going_plans p where (p.run_id = t.run_id) and (p.plan::text = t.data ->> 'plan') order by p.run_id, p.plan for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_plans p where (p.run_id = t.run_id) and (p.plan::text = t.data ->> 'plan') order by p.run_id, p.plan) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_2_exists, source_fact_3_exists, source_fact_7_values, source_fact_8_values, source_fact_9_required, source_fact_9_parties, source_fact_10_required, source_fact_10_parties;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not ((not source_fact_2_exists and not source_fact_3_exists) and source_fact_4_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_2_exists and not source_fact_3_exists) and source_fact_4_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_2_exists and not source_fact_3_exists) and source_fact_4_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_2_exists and not source_fact_3_exists) and source_fact_4_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_0_present) homes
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
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.shape, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_runs p where (p.id = t.run_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p where p.shape >= 2), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_4.present, false), source_home_4.project, source_home_4.owner, source_home_4.parties into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_exists, source_fact_3_required, source_fact_3_parties, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_4 on true;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select null::text as project where false) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not ((true) and source_fact_2_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((true) and source_fact_2_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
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
create or replace function public.going_runs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.going_runs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
  awaited boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_4_present boolean := false; source_fact_4_project text; source_fact_4_owner text; source_fact_4_parties text[];
source_fact_8_values text[] := '{}'::text[];
source_1_present boolean := false;
source_fact_3_present boolean := false; source_fact_3_project text; source_fact_3_owner text; source_fact_3_parties text[];
source_2_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_7_values text[] := '{}'::text[];
source_fact_9_required boolean := false; source_fact_9_parties text[] := '{}'::text[];
source_fact_10_required boolean := false; source_fact_10_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.context is distinct from old.context or new.issues is distinct from old.issues or new.words is distinct from old.words or new.author_login is distinct from old.author_login or new.writer_origin is distinct from old.writer_origin or new.writer_person is distinct from old.writer_person or new.writer_project is distinct from old.writer_project or new.writer_recorded is distinct from old.writer_recorded); copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if tg_op = 'INSERT' or replacing then
  new.writer_origin := null;
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (jsonb_build_object('kind', 'user', 'id', t.author_login))->>'project';
    new.writer_person := case when (jsonb_build_object('kind', 'user', 'id', t.author_login))->>'kind' = 'user' then (jsonb_build_object('kind', 'user', 'id', t.author_login))->>'id' end;
    new.writer_recorded := false;
  end if;
else
  new.writer_origin := old.writer_origin;
end if;
t := new;
if tg_op = 'INSERT' or replacing or was_unfilled or new.writer_project_known is null then
  select * into recorded_writer from public.dispatch_writer_keys((jsonb_build_object('kind', 'user', 'id', t.author_login))::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), ('person:' || t.author_login)::text, (null::text)::text, t.writer_origin);
  awaited := recorded_writer.awaited;
end if;
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := recorded_writer.writer_project;
  new.writer_project_known := recorded_writer.writer_project_known;
  new.recipient_project := recorded_writer.recipient_project;
end if;
t := new;
if true then
if (t.context ->> 'project') is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.context ->> 'project') and ((nullif(current_setting('dispatch.viewer_open', true), '') is null or p.key = any((select public.dispatch_viewer_projects())::text[]))) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_4.present, false), source_home_4.project, source_home_4.owner, source_home_4.parties, array(select (p.key)::text from source_rows p) into source_0_present, source_fact_2_exists, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties, source_fact_8_values from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_4 on true;
end if;
end if;
if true then
if (t.context ->> 'issue') is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.context ->> 'issue') and ((nullif(current_setting('dispatch.viewer_open', true), '') is null or p.project_key = any((select public.dispatch_viewer_projects())::text[]))) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties into source_1_present, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = any(t.issues)) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), array(select (p.project_key)::text from source_rows p) into source_2_present, source_fact_0_exists, source_fact_5_values;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.continues is distinct from old.continues) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.continues) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.continues is distinct from old.continues) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.going_runs p where (p.id = t.continues) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_runs p where (p.id = t.continues) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_exists, source_fact_6_values, source_fact_7_values, source_fact_9_required, source_fact_9_parties, source_fact_10_required, source_fact_10_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_1_exists and not source_fact_2_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_1_exists and not source_fact_2_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties, (case when source_fact_3_project is null and source_fact_3_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_3_project is null and source_fact_3_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_3_present union all select 1 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties, (case when source_fact_4_project is null and source_fact_4_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_4_project is null and source_fact_4_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_4_present union all select 2 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 3 as place, (null::text)::text as project, ('person:' || t.author_login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.author_login)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_1_exists and not source_fact_2_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties, (case when source_fact_3_project is null and source_fact_3_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_3_project is null and source_fact_3_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_3_present union all select 1 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties, (case when source_fact_4_project is null and source_fact_4_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_4_project is null and source_fact_4_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_4_present union all select 2 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 3 as place, (null::text)::text as project, ('person:' || t.author_login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.author_login)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_1_exists and not source_fact_2_exists)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties, (case when source_fact_3_project is null and source_fact_3_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_3_project is null and source_fact_3_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_3_present and (t.writer_decides is distinct from true) union all select 1 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties, (case when source_fact_4_project is null and source_fact_4_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_4_project is null and source_fact_4_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_4_present and (t.writer_decides is distinct from true) union all select 2 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 3 as place, (null::text)::text as project, ('person:' || t.author_login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.author_login)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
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
if awaited and (new.project_key is null or new.writer_decides) and current_setting('dispatch.key_fill', true) is distinct from 'going_runs' then
  if not exists (select from public.key_fills fill where fill.table_name = 'going_runs' and fill.started_at is not null) then
    new.project_key := null;
    new.writer_decides := null;
    new.owner := null;
    new.parties := null;
    if ('person:' || t.author_login)::text like 'session:_%' then new.writer_origin := 'conversation'; end if;
  end if;
end if;
return new;
end
$$;
create or replace function public.item_person_mentions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.comment_id is not null) and not source_1_present or (t.ask_id is not null) and not source_0_present or (t.message_id is not null) and not source_2_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.comment_id is not null) and not source_1_present or (t.ask_id is not null) and not source_0_present or (t.message_id is not null) and not source_2_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.comment_id is not null) and not source_1_present or (t.ask_id is not null) and not source_0_present or (t.message_id is not null) and not source_2_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present union all select 1 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present union all select 2 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present union all select 3 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_1_present or (t.ask_id is not null) and not source_0_present or (t.message_id is not null) and not source_2_present) homes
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
create or replace function public.kept_delivery_expiries_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists and not source_fact_2_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 1 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) homes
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
create or replace function public.message_block_state_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.message_id is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.message_id is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.message_id is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.message_id is not null) and not source_0_present) homes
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
create or replace function public.message_blocks_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.message_id is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.message_id is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.message_id is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.message_id is not null) and not source_0_present) homes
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
create or replace function public.message_deliveries_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.message_deliveries%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
  awaited boolean := false; error_project text;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_1_exists boolean := false;
source_fact_2_present boolean := false; source_fact_2_project text; source_fact_2_owner text; source_fact_2_parties text[];
source_fact_3_values text[] := '{}'::text[];
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.message_id is distinct from old.message_id); copy_replacing := (new.message_id is distinct from old.message_id); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null or old.project_key = '!'; end if;
t := new;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.message_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.messages p where (p.id = t.message_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.message_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), coalesce(source_home_2.present, false), source_home_2.project, source_home_2.owner, source_home_2.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_exists, source_fact_1_exists, source_fact_2_present, source_fact_2_project, source_fact_2_owner, source_fact_2_parties, source_fact_3_values, source_fact_4_required, source_fact_4_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_2 on true;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_3_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not source_fact_1_exists and not ((t.message_id is not null) and not source_0_present)) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if new.error is not null and (was_unfilled or (tg_op = 'INSERT' or new.error is distinct from old.error or new.error_author is distinct from old.error_author)) then
  select coalesce(credential.project, case when held.placed_by_broker then held.project_key end), coalesce(credential.project is null and named.id <> '' and held.project_key is null, false)
  into error_project, awaited from (select (select p.key from public.projects p where p.key = coalesce(case when (tg_op = 'INSERT' or new.error is distinct from old.error or new.error_author is distinct from old.error_author) then public.dispatch_viewer_project() end, new.error_author ->> 'project')) as project) credential
  cross join (select case when new.error_author ->> 'kind' = 'session' then new.error_author ->> 'id' end as id) named left join public.agent_sessions held on held.id = named.id;
  new.copied_project_keys := coalesce((select array_agg(distinct project order by project) from unnest(new.copied_project_keys || array[coalesce(error_project, '')]) project where project is distinct from ''), '{}');
  t := new;
end if;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not ((t.message_id is not null) and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.message_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.message_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.message_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties where source_fact_2_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.message_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not ((t.message_id is not null) and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.message_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_3_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.message_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_3_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.message_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_3_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_4_parties as parties where source_fact_4_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_4_parties as parties where source_fact_4_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_4_parties as parties where source_fact_4_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties where source_fact_2_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.message_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not ((t.message_id is not null) and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.message_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.message_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.message_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.message_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
if awaited and current_setting('dispatch.key_fill', true) is distinct from 'message_deliveries' then
  if not exists (select from public.key_fills fill where fill.table_name = 'message_deliveries' and fill.started_at is not null) then
    new.target_project_keys := null;
  end if;
end if;
return new;
end
$$;
create or replace function public.message_send_request_keys_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.message_id is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.message_id is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.message_id is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.message_id is not null) and not source_0_present) homes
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
create or replace function public.messages_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.messages%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
  awaited boolean := false; recipient_awaited boolean := false;
source_scan boolean;
marked_every_project boolean := false;
source_0_present boolean := false;
source_fact_3_present boolean := false; source_fact_3_project text; source_fact_3_owner text; source_fact_3_parties text[];
source_1_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_2_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_1_exists boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_6_values text[] := '{}'::text[];
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_9_required boolean := false; source_fact_9_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_4_values text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.author is distinct from old.author or new.body is distinct from old.body or new.issue_key is distinct from old.issue_key or new.target is distinct from old.target or new.in_reply_to is distinct from old.in_reply_to or new.replies_to_quote is distinct from old.replies_to_quote or new.replies_to_block is distinct from old.replies_to_block or new.writer_origin is distinct from old.writer_origin or new.writer_person is distinct from old.writer_person or new.writer_project is distinct from old.writer_project or new.writer_recorded is distinct from old.writer_recorded); copy_replacing := (new.in_reply_to is distinct from old.in_reply_to or new.replies_to_quote is distinct from old.replies_to_quote or new.replies_to_block is distinct from old.replies_to_block); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
marked_every_project := coalesce((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-outbox'), false);
if tg_op = 'UPDATE' and not was_unfilled then was_unfilled := ('*' = any(old.target_project_keys)) and not marked_every_project; end if;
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
  select named.recipient_project, named.recipient_person, named.recipient_sight, named.awaited into new.recipient_project, new.recipient_person, new.recipient_decided, recipient_awaited from public.dispatch_recipient_keys((t.target)::text, true) named;
elsif old.recipient_decided is not null then
  new.recipient_project := old.recipient_project;
  new.recipient_person := old.recipient_person;
  new.recipient_decided := old.recipient_decided;
else
  select named.recipient_project, named.recipient_person, named.recipient_sight, named.awaited into new.recipient_project, new.recipient_person, new.recipient_decided, recipient_awaited from public.dispatch_recipient_keys((t.target)::text, false) named;
end if;
t := new;
if tg_op = 'INSERT' or replacing or was_unfilled or new.writer_project_known is null then
  select * into recorded_writer from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (t.target)::text, t.recipient_decided is not null, t.recipient_project, t.recipient_person, t.writer_origin);
  awaited := recorded_writer.awaited or recorded_writer.project_key is null and recipient_awaited;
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
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties into source_0_present, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.author is distinct from old.author or new.body is distinct from old.body) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.author ->> 'kind' = 'system') and (t.author ->> 'id' = 'dispatch-reviewer') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.author is distinct from old.author or new.body is distinct from old.body) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.asks p where (p.id = substring(t.body from '([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) again, so that')::uuid) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = substring(t.body from '([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) again, so that')::uuid) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!'), array(select (p.project_key)::text from source_rows p) into source_1_present, source_fact_2_exists, source_fact_7_values;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.in_reply_to is distinct from old.in_reply_to or new.replies_to_block is distinct from old.replies_to_block or new.replies_to_quote is distinct from old.replies_to_quote) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if ((t.replies_to_quote is not null or t.replies_to_block is not null)) and (t.in_reply_to) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.in_reply_to is distinct from old.in_reply_to or new.replies_to_block is distinct from old.replies_to_block or new.replies_to_quote is distinct from old.replies_to_quote) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.messages p where (p.id = t.in_reply_to) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.in_reply_to) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_0_exists, source_fact_1_exists, source_fact_5_values, source_fact_6_values, source_fact_8_required, source_fact_8_parties, source_fact_9_required, source_fact_9_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.in_reply_to is distinct from old.in_reply_to)) then
if (t.in_reply_to) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.in_reply_to is distinct from old.in_reply_to) then
    perform 1 from public.messages p where (p.id = t.in_reply_to) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.parties, p.project_key from public.messages p where (p.id = t.in_reply_to) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.parties))::text from source_rows p where p.project_key is null) into source_3_present, source_fact_4_values;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present)) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then array(select distinct person from (select unnest(home.parties) as person union all select unnest(source_fact_4_values) as person) thread where person like 'person:%' order by person) end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present)))) and not (exists (select from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties, (case when source_fact_3_project is null and source_fact_3_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_3_project is null and source_fact_3_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_3_present union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (false)::boolean as writer_decides, ('parent')::text as writer_origin where (t.issue_key is not null) and not source_0_present union all select 3 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then array(select distinct person from (select unnest(home.parties) as person union all select unnest(source_fact_4_values) as person) thread where person like 'person:%' order by person) end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present)))) and not (exists (select from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties, (case when source_fact_3_project is null and source_fact_3_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_3_project is null and source_fact_3_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_3_present union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (false)::boolean as writer_decides, ('parent')::text as writer_origin where (t.issue_key is not null) and not source_0_present union all select 3 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then array(select distinct person from (select unnest(home.parties) as person union all select unnest(source_fact_4_values) as person) thread where person like 'person:%' order by person) end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present)))) and not (exists (select from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties, (case when source_fact_3_project is null and source_fact_3_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_3_project is null and source_fact_3_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_3_present union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (false)::boolean as writer_decides, ('parent')::text as writer_origin where (t.issue_key is not null) and not source_0_present union all select 3 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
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
if awaited and (new.project_key is null or new.writer_decides) and current_setting('dispatch.key_fill', true) is distinct from 'messages' then
  if not exists (select from public.key_fills fill where fill.table_name = 'messages' and fill.started_at is not null) then
    new.project_key := null;
    new.writer_decides := null;
    new.owner := null;
    new.parties := null;
    new.recipient_project := null;
    new.recipient_person := null;
    new.recipient_decided := null;
    if (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text like 'session:_%' then new.writer_origin := 'conversation'; end if;
  end if;
end if;
return new;
end
$$;
create or replace function public.outbox_role_copy_expiries_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (true) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_0_present) homes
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
create or replace function public.post_body_history_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.post_body_history%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_2_exists boolean := false;
source_fact_4_present boolean := false; source_fact_4_project text; source_fact_4_owner text; source_fact_4_parties text[];
source_1_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_3_exists boolean := false;
source_fact_5_present boolean := false; source_fact_5_project text; source_fact_5_owner text; source_fact_5_parties text[];
source_fact_6_values text[] := '{}'::text[];
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.comment_id is distinct from old.comment_id or new.message_id is distinct from old.message_id or new.body is distinct from old.body); copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null or old.project_key = '!'; end if;
t := new;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.comment_id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!'), exists (select from source_rows p where p.project_key is null), coalesce(source_home_4.present, false), source_home_4.project, source_home_4.owner, source_home_4.parties into source_0_present, source_fact_0_exists, source_fact_2_exists, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_4 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.message_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.message_id is distinct from old.message_id) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.messages p where (p.id = t.message_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id = t.message_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), coalesce(source_home_5.present, false), source_home_5.project, source_home_5.owner, source_home_5.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_1_exists, source_fact_3_exists, source_fact_5_present, source_fact_5_project, source_fact_5_owner, source_fact_5_parties, source_fact_6_values, source_fact_7_required, source_fact_7_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_5 on true;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_6_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists and not ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present)) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_7_parties as parties where source_fact_7_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_7_parties as parties where source_fact_7_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_7_parties as parties where source_fact_7_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists and not ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 1 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists and not ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 1 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists and not ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present or (t.message_id is not null) and not source_1_present) homes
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
create or replace function public.project_access_changes_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.project_access_changes%rowtype;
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
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.event_id is distinct from old.event_id)) then
if (t.event_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.event_id is distinct from old.event_id) then
    perform 1 from public.events p where (p.id = t.event_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.events p where (p.id = t.event_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.push_waits_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.push_waits%rowtype;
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
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id)) then
if (t.ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id) then
    perform 1 from public.asks p where (p.id = t.ask_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.ask_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.ask_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.question_document_revisions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.question_document_revisions%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := (new.artifact_id is distinct from old.artifact_id); copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
source_scalar_0 := (case when t.artifact_id is not null and not exists (select from public.artifacts live where live.id = t.artifact_id) and exists (select from public.question_document_removals removed where removed.artifact_id = t.artifact_id) then 'deployment' end)::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null and not (exists (select from public.question_document_removals removed where removed.artifact_id = t.artifact_id))) and not source_0_present union all select 2 as place, (null::text)::text as project, (source_scalar_0)::text as owner, (array(select distinct person from unnest(array[(source_scalar_0)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.question_owner_revisions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.question_owner_revisions%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];
source_1_present boolean := false;
source_fact_1_present boolean := false; source_fact_1_project text; source_fact_1_owner text; source_fact_1_parties text[];
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := (new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id); copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
source_scalar_0 := (case when t.artifact_id is not null and not exists (select from public.artifacts live where live.id = t.artifact_id) and exists (select from public.question_document_removals removed where removed.artifact_id = t.artifact_id) then 'deployment' end)::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_1.present, false), source_home_1.project, source_home_1.owner, source_home_1.parties into source_1_present, source_fact_1_present, source_fact_1_project, source_fact_1_owner, source_fact_1_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_1 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties where source_fact_1_present union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.issue_key is not null) and not source_0_present or (t.artifact_id is not null and not (exists (select from public.question_document_removals removed where removed.artifact_id = t.artifact_id))) and not source_1_present union all select 3 as place, (null::text)::text as project, (source_scalar_0)::text as owner, (array(select distinct person from unnest(array[(source_scalar_0)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.question_version_revisions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.question_version_revisions%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := (new.artifact_id is distinct from old.artifact_id); copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
source_scalar_0 := (case when t.artifact_id is not null and not exists (select from public.artifacts live where live.id = t.artifact_id) and exists (select from public.question_document_removals removed where removed.artifact_id = t.artifact_id) then 'deployment' end)::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null and not (exists (select from public.question_document_removals removed where removed.artifact_id = t.artifact_id))) and not source_0_present union all select 2 as place, (null::text)::text as project, (source_scalar_0)::text as owner, (array(select distinct person from unnest(array[(source_scalar_0)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.reference_excerpt_freshness_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.reference_excerpt_freshness%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.artifact_id is distinct from old.artifact_id); copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.reference_excerpt_owed_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.reference_excerpt_owed%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.artifact_id is distinct from old.artifact_id); copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.session_owners_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.session_owners%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.session_id is distinct from old.session_id)) and (t.session_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.session_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.session_id));
  end if;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.session_id is distinct from old.session_id)) then
if (t.session_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.session_id is distinct from old.session_id) then
    perform 1 from public.agent_sessions p where (p.id = t.session_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.session_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, (null::text)::text as project, ('session:' || t.session_id)::text as owner, (array(select distinct person from unnest(array[('session:' || t.session_id)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
create or replace function public.user_agent_thread_dismissed_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.message_id is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.message_id is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.message_id is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.message_id is not null) and not source_0_present) homes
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
create or replace function public.user_ask_snooze_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.user_ask_snooze%rowtype;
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
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id)) then
if (t.ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id) then
    perform 1 from public.asks p where (p.id = t.ask_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.ask_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.ask_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
create or replace function public.user_threads_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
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
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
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
create or replace function public.word_questions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.word_questions%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
marked_nobody boolean := false;
source_0_present boolean := false;
source_fact_8_present boolean := false; source_fact_8_project text; source_fact_8_owner text; source_fact_8_parties text[];
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];
source_fact_6_present boolean := false; source_fact_6_project text; source_fact_6_owner text; source_fact_6_parties text[];
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_5_required boolean := false; source_fact_5_parties text[] := '{}'::text[];
source_fact_7_present boolean := false; source_fact_7_project text; source_fact_7_owner text; source_fact_7_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
marked_nobody := coalesce((t.person is null and not (exists (select from public.definitions p where t.source = 'define' and 'define:' || p.id::text = t.text_key and p.id = (case when (substr(t.text_key, 8)) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (substr(t.text_key, 8))::uuid end)) or exists (select from public.events p where t.source = 'event' and p.id = t.event_id) or exists (select from public.projects p where p.key = t.project))), false);
t := new;
t := new;
if true then
if (t.project) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_8.present, false), source_home_8.project, source_home_8.owner, source_home_8.parties into source_0_present, source_fact_8_present, source_fact_8_project, source_fact_8_owner, source_fact_8_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_8 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source is distinct from old.source or new.text_key is distinct from old.text_key)) then
if (t.source = 'define') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source is distinct from old.source or new.text_key is distinct from old.text_key) then
    perform 1 from public.definitions p where ('define:' || p.id::text = t.text_key) and (p.id = (case when (substr(t.text_key, 8)) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (substr(t.text_key, 8))::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.definitions p where ('define:' || p.id::text = t.text_key) and (p.id = (case when (substr(t.text_key, 8)) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (substr(t.text_key, 8))::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_6.present, false), source_home_6.project, source_home_6.owner, source_home_6.parties into source_1_present, source_fact_0_values, source_fact_2_exists, source_fact_4_required, source_fact_4_parties, source_fact_6_present, source_fact_6_project, source_fact_6_owner, source_fact_6_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_6 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.event_id is distinct from old.event_id or new.source is distinct from old.source)) then
if (t.source = 'event') and (t.event_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.event_id is distinct from old.event_id or new.source is distinct from old.source) then
    perform 1 from public.events p where (p.id = t.event_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.events p where (p.id = t.event_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_7.present, false), source_home_7.project, source_home_7.owner, source_home_7.parties into source_2_present, source_fact_1_values, source_fact_3_exists, source_fact_5_required, source_fact_5_parties, source_fact_7_present, source_fact_7_project, source_fact_7_owner, source_fact_7_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_7 on true;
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
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (marked_nobody) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (marked_nobody) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (marked_nobody) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present union all select 1 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present union all select 2 as place, (source_fact_8_project)::text as project, (source_fact_8_owner)::text as owner, (source_fact_8_parties)::text[] as parties where source_fact_8_present union all select 3 as place, (null::text)::text as project, (case when t.person is null then 'deployment' else 'person:' || t.person end)::text as owner, (array(select distinct person from unnest(array[(case when t.person is null then 'deployment' else 'person:' || t.person end)::text]) person where person like 'person:%'))::text[] as parties ) homes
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
create or replace function public.write_suggestions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.write_suggestions%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_1_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_33_exists boolean := false;
source_2_present boolean := false;
source_fact_44_present boolean := false; source_fact_44_project text; source_fact_44_owner text; source_fact_44_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_4_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_5_present boolean := false;
source_fact_15_values text[] := '{}'::text[];
source_fact_34_exists boolean := false;
source_fact_39_exists boolean := false;
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_45_present boolean := false; source_fact_45_project text; source_fact_45_owner text; source_fact_45_parties text[];
source_7_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_8_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_9_present boolean := false;
source_fact_46_present boolean := false; source_fact_46_project text; source_fact_46_owner text; source_fact_46_parties text[];
source_10_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_11_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_12_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_13_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_14_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_18_values text[] := '{}'::text[];
source_fact_30_exists boolean := false;
source_fact_43_required boolean := false; source_fact_43_parties text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_31_exists boolean := false;
source_16_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_32_exists boolean := false;
source_17_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_16_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_fact_41_required boolean := false; source_fact_41_parties text[] := '{}'::text[];
source_18_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_17_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_38_required boolean := false; source_fact_38_parties text[] := '{}'::text[];
source_fact_42_required boolean := false; source_fact_42_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) and (t.suggested_kind = 'session' and t.suggested_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.suggested_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.suggested_id));
  end if;
end if;
t := new;
t := new;
if true then
if (t.suggested_project_key) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.suggested_project_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_1_values, source_fact_20_exists;
end if;
end if;
if true then
if (t.suggested_kind = 'project') and (t.suggested_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.suggested_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_1_present, source_fact_14_values, source_fact_33_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.source_issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.source_issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.source_issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_44.present, false), source_home_44.project, source_home_44.owner, source_home_44.parties into source_2_present, source_fact_44_present, source_fact_44_project, source_fact_44_owner, source_fact_44_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_44 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.suggested_issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.suggested_issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.suggested_issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_3_present, source_fact_0_values, source_fact_19_exists;
end if;
end if;
if true then
if (t.suggested_kind = 'issue') and (t.suggested_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.suggested_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_4_present, source_fact_2_values, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'session') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.suggested_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = t.suggested_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_5_present, source_fact_15_values, source_fact_34_exists, source_fact_39_exists, source_fact_40_required, source_fact_40_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_artifact_id is distinct from old.source_artifact_id)) then
if (t.source_artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_artifact_id is distinct from old.source_artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.source_artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.source_artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_45.present, false), source_home_45.project, source_home_45.owner, source_home_45.parties into source_6_present, source_fact_45_present, source_fact_45_project, source_fact_45_owner, source_fact_45_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_45 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.suggested_id or p.id::text = t.suggested_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.suggested_id or p.id::text = t.suggested_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_7_present, source_fact_3_values, source_fact_22_exists, source_fact_35_required, source_fact_35_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.suggested_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.suggested_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_8_present, source_fact_4_values, source_fact_23_exists, source_fact_36_required, source_fact_36_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_ask_id is distinct from old.source_ask_id)) then
if (t.source_ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_ask_id is distinct from old.source_ask_id) then
    perform 1 from public.asks p where (p.id = t.source_ask_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.source_ask_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_46.present, false), source_home_46.project, source_home_46.owner, source_home_46.parties into source_9_present, source_fact_46_present, source_fact_46_project, source_fact_46_owner, source_fact_46_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_46 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'ask') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.asks p where (p.id::text = t.suggested_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.suggested_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_10_present, source_fact_7_values, source_fact_26_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.suggested_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_8_values, source_fact_27_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'comment') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.comments p where (p.id::text = t.suggested_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = t.suggested_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_12_present, source_fact_5_values, source_fact_24_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.suggested_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_13_present, source_fact_6_values, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'result') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.check_results p where (p.id::text = t.suggested_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.suggested_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_14_present, source_fact_11_values, source_fact_18_values, source_fact_30_exists, source_fact_43_required, source_fact_43_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.suggested_id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.suggested_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_15_present, source_fact_12_values, source_fact_31_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'handoff') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.suggested_id) and (p.id = (case when (t.suggested_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.suggested_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.suggested_id) and (p.id = (case when (t.suggested_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.suggested_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_16_present, source_fact_13_values, source_fact_32_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'message') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.messages p where (p.id::text = t.suggested_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = t.suggested_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_17_present, source_fact_9_values, source_fact_16_values, source_fact_28_exists, source_fact_37_required, source_fact_37_parties, source_fact_41_required, source_fact_41_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.suggested_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.messages p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_18_present, source_fact_10_values, source_fact_17_values, source_fact_29_exists, source_fact_38_required, source_fact_38_parties, source_fact_42_required, source_fact_42_parties;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select '!'::text as project where (t.source_issue_key is not null) and not source_2_present or (t.source_artifact_id is not null) and not source_6_present or (t.source_ask_id is not null) and not source_9_present or (t.suggested_issue_key is not null) and not source_3_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select '!'::text as project where (t.source_issue_key is not null) and not source_2_present or (t.source_artifact_id is not null) and not source_6_present or (t.source_ask_id is not null) and not source_9_present or (t.suggested_issue_key is not null) and not source_3_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select '!'::text as project where (t.source_issue_key is not null) and not source_2_present or (t.source_artifact_id is not null) and not source_6_present or (t.source_ask_id is not null) and not source_9_present or (t.suggested_issue_key is not null) and not source_3_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_39_exists union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_39_exists union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_39_exists union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select source_fact_43_parties as parties where source_fact_43_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_44_project)::text as project, (source_fact_44_owner)::text as owner, (source_fact_44_parties)::text[] as parties where source_fact_44_present union all select 1 as place, (source_fact_45_project)::text as project, (source_fact_45_owner)::text as owner, (source_fact_45_parties)::text[] as parties where source_fact_45_present union all select 2 as place, (source_fact_46_project)::text as project, (source_fact_46_owner)::text as owner, (source_fact_46_parties)::text[] as parties where source_fact_46_present union all select 3 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.source_issue_key is not null) and not source_2_present or (t.source_artifact_id is not null) and not source_6_present or (t.source_ask_id is not null) and not source_9_present) homes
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
delete from public.schema_migrations where version = 20261231231143;
