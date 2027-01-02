-- 20270102123008_kept_delivery_forwards_keys.up.sql: a row of kept_delivery_forwards takes the keys of its post, as a row
-- of kept_delivery_expiries does. The row names a comment or a message, and a reader who may not read that post reads no
-- forward of it.
--
-- The columns have no default: an earlier build does not write the table. A row from before gets its keys from its next
-- write or from the key fill.
--
-- The stamp of the table comes first, because it locks no table. A comment and a message pass their keys on to the table
-- from 20270102123009_kept_delivery_forwards_passes, since 20270101125500_insert_pass,
-- 20270101140020_direct_post_stamps, 20270102002800_comment_act_tables and
-- 20270102034217_thread_follows_leave_the_key_fill, files that main holds, write their functions again without it. The
-- rest locks kept_delivery_forwards alone, which the outbox writes when it reads a forward notice, so the outbox waits no
-- longer than the lock_timeout. It ends with the table's row security, which 20261229080407_content_policy_other, a file
-- that main holds, does not give it.
set local lock_timeout = '500ms';
create or replace function public.kept_delivery_forwards_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.kept_delivery_forwards%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];
source_fact_6_present boolean := false; source_fact_6_project text; source_fact_6_owner text; source_fact_6_parties text[];
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_5_required boolean := false; source_fact_5_parties text[] := '{}'::text[];
source_fact_7_present boolean := false; source_fact_7_project text; source_fact_7_owner text; source_fact_7_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind)) then
if (t.post_kind = 'comment') and (t.post_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) then
    perform 1 from public.comments p where (p.id = t.post_id) order by p.created_at, p.id for key share;
  end if;
  select true, array(select (unnest(p.target_project_keys))::text), coalesce(((p.project_key is null and p.owner is null) or p.target_project_keys is null), false), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[] into source_0_present, source_fact_0_values, source_fact_2_exists, source_fact_4_required, source_fact_4_parties, source_fact_6_present, source_fact_6_project, source_fact_6_owner, source_fact_6_parties from public.comments p where (p.id = t.post_id);
  if not found then source_0_present := false; source_fact_0_values := '{}'::text[]; source_fact_2_exists := false; source_fact_4_required := false; source_fact_4_parties := '{}'::text[]; source_fact_6_present := false; end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind)) then
if (t.post_kind in ('message', 'broadcast')) and (t.post_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) then
    perform 1 from public.messages p where (p.id = t.post_id) order by p.created_at, p.id for key share;
  end if;
  select true, array(select (unnest(p.target_project_keys))::text), coalesce(((p.project_key is null and p.owner is null) or p.target_project_keys is null), false), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[] into source_1_present, source_fact_1_values, source_fact_3_exists, source_fact_5_required, source_fact_5_parties, source_fact_7_present, source_fact_7_project, source_fact_7_owner, source_fact_7_parties from public.messages p where (p.id = t.post_id);
  if not found then source_1_present := false; source_fact_1_values := '{}'::text[]; source_fact_3_exists := false; source_fact_5_required := false; source_fact_5_parties := '{}'::text[]; source_fact_7_present := false; end if;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present union all select 1 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) homes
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
revoke all on function public.kept_delivery_forwards_row_security_stamp() from public;
alter table public.kept_delivery_forwards add column project_key text, add column owner text, add column parties text[], add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (project_key, owner, parties, target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.kept_delivery_forwards to dispatch_reader;
  end if;
end
$$;

-- A changed post must find its forwards without scanning the forwards of other posts. The table is new in this release,
-- and the outbox writes one row for each forwarded copy.
-- squawk-ignore require-concurrent-index-creation
create index kept_delivery_forwards_post
    on public.kept_delivery_forwards (post_id);
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "owner", "parties", "post_id", "post_kind", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.kept_delivery_forwards for each row execute function public.kept_delivery_forwards_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.kept_delivery_forwards for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.kept_delivery_forwards_row_security_stamp();
alter table only "public"."kept_delivery_forwards" enable row level security;
create policy dispatch_row_security on "public"."kept_delivery_forwards" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or ((select coalesce(jsonb_object_agg(k, 1), '{}') from unnest(((select public.dispatch_viewer_projects()))::text[]) k) ?& "target_project_keys" and array_position("target_project_keys", null) is null)) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or ((select coalesce(jsonb_object_agg(k, 1), '{}') from unnest(((select public.dispatch_viewer_projects()))::text[]) k) ?& "target_project_keys" and array_position("target_project_keys", null) is null)) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."kept_delivery_forwards" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."kept_delivery_forwards" to dispatch_open using (true) with check (true);
