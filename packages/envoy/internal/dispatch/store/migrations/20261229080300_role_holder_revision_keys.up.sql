-- replaces: 20261229080300_role_holder_revision_keys.up.sql sha256:4e802b2d0dd9edf1afe3f529b2eb953ccb2a04969be4a9c8679dd3f47b382c07
-- This file makes no trigger that writes the keys of rows. Its first text did, and a database that ran that text loses them
-- with 20261231014500_key_triggers_out.
-- A row of issue_role_holder_revisions stores its issue's project, as the role holders that it counts do.
--
-- The column has no default: an earlier build writes without it. A row from before gets its key from its next write or
-- from the key fill.
--
-- The function comes first, because it locks no table. The rest locks issue_role_holder_revisions alone, which each change
-- of an issue's role holders writes, so such a change waits no longer than the lock_timeout.
set local lock_timeout = '500ms';
create or replace function public.issue_role_holder_revisions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.issue_role_holder_revisions%rowtype;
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
revoke all on function public.issue_role_holder_revisions_row_security_stamp() from public;
alter table public.issue_role_holder_revisions add column project_key text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (project_key) on public.issue_role_holder_revisions to dispatch_reader;
  end if;
end
$$;
