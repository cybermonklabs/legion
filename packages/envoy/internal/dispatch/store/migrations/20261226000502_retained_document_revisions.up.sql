-- Actual artifact deletion records the source of deployment-owned document revisions.
set local lock_timeout = '500ms';

create table public.question_document_removals (
  artifact_id uuid primary key,
  removed_xid xid8 not null default pg_current_xact_id()
);
do $$
begin
  if exists (select from pg_roles where rolname = 'dispatch_reader') then
    grant select (artifact_id, removed_xid) on public.question_document_removals to dispatch_reader;
  end if;
end $$;
revoke all on public.question_document_removals from public, dispatch_app;
grant select on public.question_document_removals to dispatch_app;
alter table public.question_document_removals enable row level security;
create policy dispatch_row_security on public.question_document_removals to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.question_document_removals using (not (select public.dispatch_request_role()));

create function public.question_document_removal_proof() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_level = 'STATEMENT' then
    if tg_when = 'BEFORE' then
      set constraints public.artifacts_question_document_removal_proof deferred;
    else
      set constraints public.artifacts_question_document_removal_proof immediate;
    end if;
  else
    insert into public.question_document_removals (artifact_id) values (old.id) on conflict (artifact_id) do nothing;
  end if;
  return null;
end $$;
revoke all on function public.question_document_removal_proof() from public;
create trigger artifacts_question_document_removal_begin before delete on public.artifacts
  for each statement execute function public.question_document_removal_proof();
create constraint trigger artifacts_question_document_removal_proof after delete on public.artifacts
  deferrable initially immediate for each row execute function public.question_document_removal_proof();
create trigger artifacts_question_document_removal_finish after delete on public.artifacts
  for each statement execute function public.question_document_removal_proof();

create or replace function public.question_document_revisions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.question_document_revisions; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];
source_scalar_0 text := null;

begin
if tg_op = 'UPDATE' then replacing := (new.artifact_id is distinct from old.artifact_id); copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
source_scalar_0 := (case when t.artifact_id is not null and not exists (select from public.artifacts live where live.id = t.artifact_id) and exists (select from public.question_document_removals removed where removed.artifact_id = t.artifact_id) then 'deployment' end)::text;
t := new;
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
    select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties
      into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.artifact_id is not null and not (exists (select from public.question_document_removals removed where removed.artifact_id = t.artifact_id))) and not source_0_present then
  raise exception 'the named parent of question_document_revisions is missing' using errcode = 'foreign_key_violation';
end if;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, (null::text)::text as project, (source_scalar_0)::text as owner, (array(select distinct person from unnest(array[(source_scalar_0)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, (null::text)::text as project, (source_scalar_0)::text as owner, (array(select distinct person from unnest(array[(source_scalar_0)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.question_document_revisions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.question_document_revisions for each row execute function public.question_document_revisions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.question_document_revisions for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.question_document_revisions_row_security_stamp();
create or replace function public.question_version_revisions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.question_version_revisions; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];
source_scalar_0 text := null;

begin
if tg_op = 'UPDATE' then replacing := (new.artifact_id is distinct from old.artifact_id); copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
source_scalar_0 := (case when t.artifact_id is not null and not exists (select from public.artifacts live where live.id = t.artifact_id) and exists (select from public.question_document_removals removed where removed.artifact_id = t.artifact_id) then 'deployment' end)::text;
t := new;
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
    select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties
      into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.artifact_id is not null and not (exists (select from public.question_document_removals removed where removed.artifact_id = t.artifact_id))) and not source_0_present then
  raise exception 'the named parent of question_version_revisions is missing' using errcode = 'foreign_key_violation';
end if;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, (null::text)::text as project, (source_scalar_0)::text as owner, (array(select distinct person from unnest(array[(source_scalar_0)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, (null::text)::text as project, (source_scalar_0)::text as owner, (array(select distinct person from unnest(array[(source_scalar_0)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.question_version_revisions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.question_version_revisions for each row execute function public.question_version_revisions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.question_version_revisions for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.question_version_revisions_row_security_stamp();
create or replace function public.question_owner_revisions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.question_owner_revisions; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];
source_1_present boolean := false;
source_fact_1_present boolean := false; source_fact_1_project text; source_fact_1_owner text; source_fact_1_parties text[];
source_scalar_0 text := null;

begin
if tg_op = 'UPDATE' then replacing := (new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id); copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
source_scalar_0 := (case when t.artifact_id is not null and not exists (select from public.artifacts live where live.id = t.artifact_id) and exists (select from public.question_document_removals removed where removed.artifact_id = t.artifact_id) then 'deployment' end)::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing) then
if true then
  if tg_op = 'INSERT' or replacing then
    with source_rows as materialized (
      select p.project_key
      from public.issues p
      where (p.key = t.issue_key)
      order by p.key
      for key share
    )
    select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties
      into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
  else
    with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.issue_key is not null) and not source_0_present then
  raise exception 'the named parent of question_owner_revisions is missing' using errcode = 'foreign_key_violation';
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
    select (select count(*) <> 0 from source_rows), coalesce(source_home_1.present, false), source_home_1.project, source_home_1.owner, source_home_1.parties
      into source_1_present, source_fact_1_present, source_fact_1_project, source_fact_1_owner, source_fact_1_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_1 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_1.present, false), source_home_1.project, source_home_1.owner, source_home_1.parties into source_1_present, source_fact_1_present, source_fact_1_project, source_fact_1_owner, source_fact_1_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_1 on true;
  end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.artifact_id is not null and not (exists (select from public.question_document_removals removed where removed.artifact_id = t.artifact_id))) and not source_1_present then
  raise exception 'the named parent of question_owner_revisions is missing' using errcode = 'foreign_key_violation';
end if;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties where source_fact_1_present union all select 2 as place, (null::text)::text as project, (source_scalar_0)::text as owner, (array(select distinct person from unnest(array[(source_scalar_0)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties where source_fact_1_present union all select 2 as place, (null::text)::text as project, (source_scalar_0)::text as owner, (array(select distinct person from unnest(array[(source_scalar_0)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.question_owner_revisions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "issue_key", "owner", "parties", "project_key" on public.question_owner_revisions for each row execute function public.question_owner_revisions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.question_owner_revisions for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.question_owner_revisions_row_security_stamp();
create or replace function question_document_bump(bump_artifact_id uuid) returns void language plpgsql
  set enable_seqscan = off set enable_bitmapscan = off as $$
begin
  if bump_artifact_id is null then
    return;
  end if;
  perform 1 from public.artifacts source where source.id = $1 for key share;
  if not found then
    set constraints public.artifacts_question_document_removal_proof immediate;
  end if;
  -- bump:probe
  perform 1 from question_document_revisions r where r.artifact_id = $1 and r.xid = pg_current_xact_id();
  -- end:probe
  if found then
    return;
  end if;
  -- bump:fold
  with candidates as (
    select r.ctid as tid from question_document_revisions r where r.artifact_id = $1 order by r.xid limit 16
  ), locked as materialized (
    select r.ctid as tid from question_document_revisions r
    where r.ctid = any (array(select c.tid from candidates c))
    for update skip locked
  ), folded as (
    delete from question_document_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
  )
  insert into question_document_revisions (artifact_id, weight)
  select $1, 1 + coalesce(sum(f.weight), 0) from folded f;
  -- end:fold
end $$;
create or replace function question_version_bump(bump_artifact_id uuid, bump_number integer) returns void language plpgsql
  set enable_seqscan = off set enable_bitmapscan = off as $$
begin
  if bump_artifact_id is null or bump_number is null then
    return;
  end if;
  perform 1 from public.artifacts source where source.id = $1 for key share;
  if not found then
    set constraints public.artifacts_question_document_removal_proof immediate;
  end if;
  -- bump:probe
  perform 1 from question_version_revisions r where r.artifact_id = $1 and r.number = $2 and r.xid = pg_current_xact_id();
  -- end:probe
  if found then
    return;
  end if;
  -- bump:fold
  with candidates as (
    select r.ctid as tid from question_version_revisions r where r.artifact_id = $1 and r.number = $2 order by r.xid limit 16
  ), locked as materialized (
    select r.ctid as tid from question_version_revisions r
    where r.ctid = any (array(select c.tid from candidates c))
    for update skip locked
  ), folded as (
    delete from question_version_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
  )
  insert into question_version_revisions (artifact_id, number, weight)
  select $1, $2, 1 + coalesce(sum(f.weight), 0) from folded f;
  -- end:fold
end $$;
create or replace function question_owner_bump(bump_issue_key text, bump_artifact_id uuid) returns void language plpgsql
  set enable_seqscan = off set enable_bitmapscan = off as $$
begin
  if bump_issue_key is not null then
    perform 1 from public.issues source where source.key = $1 for key share;
    if not found then
      raise exception 'the named parent of question_owner_revisions is missing' using errcode = 'foreign_key_violation';
    end if;
    -- bump:issue-probe
    perform 1 from question_owner_revisions r where r.issue_key = $1 and r.xid = pg_current_xact_id();
    -- end:issue-probe
    if found then
      return;
    end if;
    -- bump:issue-fold
    with candidates as (
      select r.ctid as tid from question_owner_revisions r where r.issue_key = $1 order by r.xid limit 16
    ), locked as materialized (
      select r.ctid as tid from question_owner_revisions r
      where r.ctid = any (array(select c.tid from candidates c))
      for update skip locked
    ), folded as (
      delete from question_owner_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
    )
    insert into question_owner_revisions (issue_key, weight)
    select $1, 1 + coalesce(sum(f.weight), 0) from folded f;
    -- end:issue-fold
  elsif bump_artifact_id is not null then
    perform 1 from public.artifacts source where source.id = $2 for key share;
    if not found then
      set constraints public.artifacts_question_document_removal_proof immediate;
    end if;
    -- bump:artifact-probe
    perform 1 from question_owner_revisions r where r.artifact_id = $2 and r.xid = pg_current_xact_id();
    -- end:artifact-probe
    if found then
      return;
    end if;
    -- bump:artifact-fold
    with candidates as (
      select r.ctid as tid from question_owner_revisions r where r.artifact_id = $2 order by r.xid limit 16
    ), locked as materialized (
      select r.ctid as tid from question_owner_revisions r
      where r.ctid = any (array(select c.tid from candidates c))
      for update skip locked
    ), folded as (
      delete from question_owner_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
    )
    insert into question_owner_revisions (artifact_id, weight)
    select $2, 1 + coalesce(sum(f.weight), 0) from folded f;
    -- end:artifact-fold
  end if;
end $$;
create or replace function public.artifacts_question_revisions() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'INSERT' then
    perform question_owner_bump(new.issue_key, null);
    return null;
  end if;
  if tg_op = 'DELETE' then
    set constraints public.artifacts_question_document_removal_proof immediate;
    update public.question_document_revisions set project_key = project_key where artifact_id = old.id;
    update public.question_version_revisions set project_key = project_key where artifact_id = old.id;
    update public.question_owner_revisions set project_key = project_key where artifact_id = old.id;
  end if;
  perform question_document_bump(old.id);
  if tg_op = 'DELETE' then
    if old.is_primary then
      perform 1 from public.issues source where source.key = old.issue_key for key share;
      if found then
        perform question_owner_bump(old.issue_key, null);
      end if;
    end if;
    return null;
  end if;
  perform question_document_bump(new.id);
  if old.is_primary is distinct from new.is_primary or old.issue_key is distinct from new.issue_key then
    if old.is_primary then
      perform question_owner_bump(old.issue_key, null);
    end if;
    if new.is_primary then
      perform question_owner_bump(new.issue_key, null);
    end if;
  end if;
  return null;
end $$;
revoke all on function public.artifacts_question_revisions() from public;
create or replace function asks_question_revisions() returns trigger language plpgsql as $$
declare
  old_anchored uuid;
  new_anchored uuid;
begin
  if tg_op <> 'INSERT' then
    old_anchored := case when pg_input_is_valid(old.anchor ->> 'artifact_id', 'uuid') then (old.anchor ->> 'artifact_id')::uuid end;
    perform question_document_bump(old.block_artifact_id);
    perform question_document_bump(old_anchored);
    perform question_document_bump(old.artifact_id);
  end if;
  if tg_op <> 'DELETE' then
    new_anchored := case when pg_input_is_valid(new.anchor ->> 'artifact_id', 'uuid') then (new.anchor ->> 'artifact_id')::uuid end;
    perform question_document_bump(new.block_artifact_id);
    perform question_document_bump(new_anchored);
    perform question_document_bump(new.artifact_id);
  end if;
  if tg_op = 'DELETE' then
    if tg_op <> 'DELETE' or old.issue_key is null then
      perform question_owner_bump(old.issue_key, old.artifact_id);
    else
      perform 1 from public.issues source where source.key = old.issue_key for key share;
      if found then
        perform question_owner_bump(old.issue_key, old.artifact_id);
      end if;
    end if;
  elsif tg_op = 'UPDATE' and (old.block_artifact_id is distinct from new.block_artifact_id
      or (old.anchor ->> 'artifact_id') is distinct from (new.anchor ->> 'artifact_id')
      or old.artifact_id is distinct from new.artifact_id
      or old.issue_key is distinct from new.issue_key) then
    if old.block_artifact_id is null and old_anchored is null and old.artifact_id is null then
      perform question_owner_bump(old.issue_key, null);
    end if;
    if new.block_artifact_id is null and new_anchored is null and new.artifact_id is null then
      perform question_owner_bump(new.issue_key, null);
    end if;
  end if;
  return null;
end $$;
alter function public.asks_question_revisions() security definer;
alter function public.asks_question_revisions() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.asks_question_revisions() from public;
create or replace function comments_question_revisions() returns trigger language plpgsql as $$
begin
  if tg_op <> 'DELETE' or old.issue_key is null then
    perform question_owner_bump(old.issue_key, old.artifact_id);
  else
    perform 1 from public.issues source where source.key = old.issue_key for key share;
    if found then
      perform question_owner_bump(old.issue_key, old.artifact_id);
    end if;
  end if;
  if tg_op = 'UPDATE' then
    perform question_owner_bump(new.issue_key, new.artifact_id);
  end if;
  return null;
end $$;
alter function public.comments_question_revisions() security definer;
alter function public.comments_question_revisions() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.comments_question_revisions() from public;
create or replace function messages_search_items_queue() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    if old.issue_key is not null then
      insert into search_items_queue (kind, item_id) values ('message', old.id::text);
    end if;
  elsif tg_op = 'INSERT' then
    if new.issue_key is not null then
      insert into search_items_queue (kind, item_id) values ('message', new.id::text);
    end if;
  elsif old.issue_key is not null or new.issue_key is not null then
    insert into search_items_queue (kind, item_id) values ('message', new.id::text);
  end if;
  if tg_op = 'DELETE' then
    if tg_op <> 'DELETE' or old.issue_key is null then
      perform question_owner_bump(old.issue_key, null);
    else
      perform 1 from public.issues source where source.key = old.issue_key for key share;
      if found then
        perform question_owner_bump(old.issue_key, null);
      end if;
    end if;
  elsif tg_op = 'UPDATE' and old.issue_key is distinct from new.issue_key then
    perform question_owner_bump(old.issue_key, null);
    perform question_owner_bump(new.issue_key, null);
  end if;
  return null;
end $$;
alter function public.messages_search_items_queue() security definer;
alter function public.messages_search_items_queue() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.messages_search_items_queue() from public;
do $legacy$
begin
  if to_regprocedure('public.messages_question_revisions()') is not null then
    execute $function$create or replace function messages_question_revisions() returns trigger language plpgsql as $$
begin
  if tg_op <> 'DELETE' or old.issue_key is null then
    perform question_owner_bump(old.issue_key, null);
  else
    perform 1 from public.issues source where source.key = old.issue_key for key share;
    if found then
      perform question_owner_bump(old.issue_key, null);
    end if;
  end if;
  if tg_op = 'UPDATE' then
    perform question_owner_bump(new.issue_key, null);
  end if;
  return null;
end $$;
alter function public.messages_question_revisions() security definer;
alter function public.messages_question_revisions() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.messages_question_revisions() from public;
$function$;
  end if;
end $legacy$;
