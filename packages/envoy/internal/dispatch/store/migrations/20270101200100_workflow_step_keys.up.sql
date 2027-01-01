-- Each row of workflow_step_order stores the project of its issue. The trigger stamps it on every write from here on, and
-- the key fill gives it to the rows that stand.
--
-- Locks: ACCESS EXCLUSIVE on workflow_step_order, for a change of the catalog that rewrites no row. Open transactions can
-- delay that lock and queue later readers and writers behind it, so the wait ends after 500 ms and the runner tries again.
set local lock_timeout = '500ms';
alter table "public"."workflow_step_order" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_step_order" to dispatch_reader;
  end if;
end
$$;
create or replace function public.workflow_step_order_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.workflow_step_order%rowtype;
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
if (t.issue) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.issue is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.workflow_step_order_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update of "issue", "project_key" on public.workflow_step_order for each row execute function public.workflow_step_order_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_step_order for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.workflow_step_order_row_security_stamp();
