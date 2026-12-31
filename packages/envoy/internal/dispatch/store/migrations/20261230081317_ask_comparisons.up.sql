-- One row for each comparison of a new question with the questions that a person already answered,
-- and one for each question that was created past a refusal. dispatch ask starts a comparison, and
-- refuses the question where it finds that a person's own answer already settles it.
--
-- id is made by the command that starts the comparison, and only session reads the row. asked_of is
-- the person that the new question names. outcome is null while the comparison runs, and a reader
-- counts a row that has run for longer than its time as not made, so nothing repairs a row that a
-- stopped server left. The outcomes:
--   refused     a named answer is the person's own. question holds the new question with its
--               credentials masked, since no ask holds it.
--   no_match    no earlier question settles the new one
--   agent_only  one does, and an agent gave its answer
--   not_made    the question was not compared, or its result came too late. reason says why.
--   forced      the question was created with --force. refusal_id is the refusal that the command
--               named, and refusal_unknown is true where it named none of this session.
-- earlier holds the asks that were compared, nearest first. named holds at most five of those that
-- settle the new question, the person's own answers first, which are the ones that a refusal shows.
-- ask_id is the ask that was created after the comparison.
--
-- The columns from target_project_keys on say who may read the row. The trigger at the end of this file
-- fills them with the projects of the asks in earlier, as they are when earlier is written.
--
-- issue_key, artifact_id, ask_id and refusal_id have no foreign key: the row outlives what it names.
-- The foreign key on project_key takes SHARE ROW EXCLUSIVE on projects, so a write of a project waits
-- for this short transaction, under the runner's lock_timeout.
create table public.ask_comparisons (
  id uuid primary key,
  created_at timestamptz not null,
  project_key text references public.projects(key) on delete cascade,
  issue_key text,
  artifact_id uuid,
  session text not null,
  asked_of text,
  outcome text,
  reason text,
  earlier uuid[] not null default '{}',
  named uuid[] not null default '{}',
  model text,
  prompt_version text,
  search_ms bigint,
  model_ms bigint,
  finished_at timestamptz,
  build_commit text,
  ask_id uuid,
  refusal_id uuid,
  refusal_unknown boolean not null default false,
  question text,
  target_project_keys text[],
  target_owner_required boolean,
  target_parties text[],
  copied_project_keys text[],
  copied_owner_required boolean,
  copied_parties text[],
  constraint ask_comparisons_one_place check ((issue_key is null) <> (artifact_id is null)),
  constraint ask_comparisons_outcome check (outcome in ('refused', 'no_match', 'agent_only', 'not_made', 'forced')),
  constraint ask_comparisons_reason check (reason in ('time', 'unread', 'search', 'model', 'start', 'private', 'off')),
  constraint ask_comparisons_reason_of_not_made check ((outcome is not distinct from 'not_made') = (reason is not null)),
  constraint ask_comparisons_question_of_refused check ((outcome is not distinct from 'refused') = (question is not null)),
  constraint ask_comparisons_finished check ((outcome is null) = (finished_at is null)),
  constraint ask_comparisons_refusal_of_forced check (
    outcome is not distinct from 'forced' or (refusal_id is null and not refusal_unknown)),
  constraint ask_comparisons_one_refusal check (refusal_id is null or not refusal_unknown)
);

create index ask_comparisons_session_created on public.ask_comparisons (session, created_at);
create index ask_comparisons_project_created on public.ask_comparisons (project_key, created_at);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id, created_at, project_key, issue_key, artifact_id, session, asked_of, outcome, reason, earlier, named,
        model, prompt_version, search_ms, model_ms, finished_at, build_commit, ask_id, refusal_id, refusal_unknown, question,
        target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties)
      on public.ask_comparisons to dispatch_reader;
  end if;
end
$$;

create or replace function public.ask_comparisons_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.ask_comparisons%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_1_values text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := (new.earlier is distinct from old.earlier); was_unfilled := (old.project_key is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.earlier is distinct from old.earlier) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.earlier is distinct from old.earlier) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.asks p where (p.id = any(t.earlier)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = any(t.earlier)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!'), array(select (p.project_key)::text from source_rows p) into source_0_present, source_fact_0_exists, source_fact_1_values;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_1_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not ((t.earlier <> '{}') and not source_0_present)) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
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
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not ((t.earlier <> '{}') and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.earlier <> '{}') and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.earlier <> '{}') and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not ((t.earlier <> '{}') and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.earlier <> '{}') and not source_0_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_1_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.earlier <> '{}') and not source_0_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_1_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
select * into k from (select home.project as key_project_key, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not ((t.earlier <> '{}') and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.earlier <> '{}') and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.earlier <> '{}') and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.ask_comparisons_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "earlier", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.ask_comparisons for each row execute function public.ask_comparisons_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.ask_comparisons for each row when (((old.project_key is null) or old.target_project_keys is null) and ((new.project_key is null) or new.target_project_keys is null)) execute function public.ask_comparisons_row_security_stamp();
