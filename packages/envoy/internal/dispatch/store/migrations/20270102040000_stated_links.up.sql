-- 20270102040000_stated_links.up.sql: the links between things that somebody set and that hold now.
--
-- graph_tuples says who set a link and who ended it, with the time and the event of each, and it only grows: a read of
-- the links that hold now would pass the whole history of each. This table has one row for each link that holds now: an
-- issue that waits for an issue (needs), an issue that belongs to a component (affects), and an issue that has an
-- address outside Dispatch (has_address).
--
-- graph_tuples is the source, and the trigger of 20270102040001 alone writes this table, in the transaction that appends
-- the row there. seq is the number of that row, and at is its time. The table can be made again with no fact lost: lock
-- graph_tuples against writes, empty this table, and run
--
--   insert into public.stated_links (from_kind, from_id, kind, to_kind, to_id, seq, at)
--   select from_kind, from_id, kind, to_kind, to_id, seq, at
--   from (select distinct on (from_kind, from_id, kind, to_kind, to_id) * from public.graph_tuples
--         where from_kind = 'issue' and (kind, to_kind) in (('needs', 'issue'), ('affects', 'component'), ('has_address', 'url'))
--         order by from_kind, from_id, kind, to_kind, to_id, seq desc) newest
--   where asserted;
--
-- stated_links_address keeps an address with one issue: a second link to it fails with SQLSTATE 23505 and that name.
--
-- No foreign key holds the two ends, as none holds those of graph_tuples. A component can leave the architecture model
-- while issues still name it.
--
-- Locks: none on a table that stands. The release before this one does not name the table.
create table public.stated_links (
  from_kind text not null,
  from_id text not null,
  kind text not null,
  to_kind text not null,
  to_id text not null,
  seq bigint not null,
  at timestamptz not null,
  primary key (from_kind, from_id, kind, to_kind, to_id),
  constraint stated_links_other_end check ((from_kind, from_id) <> (to_kind, to_id))
);

create index stated_links_in on public.stated_links (to_kind, to_id, kind, from_kind, from_id);
create unique index stated_links_address on public.stated_links (to_id) where kind = 'has_address';
create index stated_links_address_folded on public.stated_links (lower(to_id)) where kind = 'has_address';

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (from_kind, from_id, kind, to_kind, to_id, seq, at) on public.stated_links to dispatch_reader;
  end if;
end
$$;

-- The stored projects of a link come from its issue and from the issue or the component at its other end.
alter table "public"."stated_links" add column if not exists "project_key" text, add column if not exists "target_project_key" text, add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key", "target_project_key", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."stated_links" to dispatch_reader;
  end if;
end
$$;
create or replace function public.stated_links_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.stated_links%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_2_present boolean := false; source_fact_2_project text; source_fact_2_owner text; source_fact_2_parties text[];
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null) or old.target_project_key is null; end if;
t := new;
t := new;
if true then
if (t.from_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.from_id) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_2.present, false), source_home_2.project, source_home_2.owner, source_home_2.parties into source_0_present, source_fact_2_present, source_fact_2_project, source_fact_2_owner, source_fact_2_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_2 on true;
end if;
end if;
if true then
if (t.to_kind = 'issue') and (t.to_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.to_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_1_exists;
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
select * into k from (select home.project as key_project_key, case when exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.from_id is not null) and not source_0_present or (t.to_kind = 'issue') and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') then '!'::text when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.from_id is not null) and not source_0_present or (t.to_kind = 'issue') and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties where source_fact_2_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.from_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.target_project_key := k.key_target_project_key;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.stated_links_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "from_id", "project_key", "target_owner_required", "target_parties", "target_project_key", "to_id", "to_kind" on public.stated_links for each row execute function public.stated_links_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.stated_links for each row when (((old.project_key is null) or old.target_project_key is null) and ((new.project_key is null) or new.target_project_key is null)) execute function public.stated_links_row_security_stamp();
alter table only "public"."stated_links" enable row level security;
create policy dispatch_row_security on "public"."stated_links" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open())))) and (("target_project_key" = '' or ("target_project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "target_project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[]))) or ("target_project_key" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open())))) and (("target_project_key" = '' or ("target_project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "target_project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[]))) or ("target_project_key" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."stated_links" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."stated_links" to dispatch_open using (true) with check (true);

-- Every row is stamped from the first insert, so there is no earlier row for the key fill.
insert into public.key_fills (table_name, started_at, done_at) values ('stated_links', now(), now());
