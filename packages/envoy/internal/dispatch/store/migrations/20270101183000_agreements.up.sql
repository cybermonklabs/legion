-- 20270101183000_agreements.up.sql: one table holds each person's agreement, with an answer or with a decision.
--
-- answer_agreements becomes agreements. A row names one thing as a whole: an answer (ask_id, answer_event_id, answer_at),
-- or a decision (artifact_id, block_id, the sum of its text and the version that changed it). 20270101183001 adds the
-- foreign key to artifacts.
--
-- The old name stays as a view of the rows about answers. A plain view of one table takes inserts, updates, deletes and
-- row locks, and "on conflict (login, answer_event_id)" finds the key of the table below it. So a release that serves
-- beside this schema goes on as before, and its rows stand in agreements.
--
-- A row takes its keys from its question, or from the document of its decision. Where no project holds that, the person who
-- agreed is its owner. The last statement gives the stored rows their keys, because a key fill that has ended visits them no
-- more. A row whose question has no key yet stays without keys, and the key fill gives them.
--
-- The key fill walks tables by their names. A running one would find a view where its table was, so this refuses while a fill
-- has begun and one of five steps has not ended: those of answer_agreements and decision_keeps, and those of the tables that
-- pass keys on to them, artifact_versions to artifacts, artifacts to asks and decision_keeps, and asks to answer_agreements.
-- No other step writes into the two, so each of those may be open. A fill starts and ends a step in two transactions. A row
-- with one time for both is no start: the migration that made its table stored it, because a new table has no row to fill.
-- agreements takes the marks of answer_agreements in key_fills, and the old row stays as done.
-- 20270101135900_agreements_wait_for_key_fill refuses in the same case, ahead of the files of the direct posts.
--
-- It locks one table, for changes of the catalog and for the few rows that it holds, and waits for that lock 1.5 s at most.
set local lock_timeout = '1500ms';

do $$ declare steps_open text; begin
  if exists (select from key_fills where started_at is not null and done_at is distinct from started_at) then
    select string_agg(step, ', ' order by step) into steps_open
    from unnest(array['artifact_versions', 'artifacts', 'asks', 'answer_agreements', 'decision_keeps']) step
    where not exists (select from key_fills where table_name = step and done_at is not null);
    if steps_open is not null then
      raise 'a key fill has begun, and these of its steps have not ended: %. They write into the tables that agreements takes the place of. Let the servers of the release before end them, and then run migrate again', steps_open;
    end if;
  end if;
end $$;

-- legion-envoy-v80.1.0 reads and writes the old name, and the view below keeps what it reads and writes.
-- squawk-ignore renaming-table
alter table answer_agreements rename to agreements;
-- agreements_answer, below, is unique over the same columns, which is the key that legion-envoy-v80.1.0 names.
-- squawk-ignore ban-drop-constraint
alter table agreements drop constraint answer_agreements_pkey;
-- No statement of legion-envoy-v80.1.0 names this constraint.
-- squawk-ignore renaming-object
alter table agreements rename constraint answer_agreements_ask_id_fkey to agreements_ask_id_fkey;
-- The indexes and the check stop the table for the moment that they take on its two rows in production.
alter table agreements
  -- squawk-ignore adding-field-with-default, adding-serial-primary-key-field
  add column id bigint generated always as identity primary key,
  add column artifact_id uuid,
  add column block_id text,
  add column text_sha256 text,
  -- It is the number of a document's version, which is an integer.
  -- squawk-ignore prefer-bigint-over-int
  add column changed_version integer,
  add column owner text,
  add column parties text[],
  -- legion-envoy-v80.1.0 reads these three from the view alone, which shows no row without them.
  -- squawk-ignore ban-drop-not-null
  alter column ask_id drop not null,
  -- squawk-ignore ban-drop-not-null
  alter column answer_event_id drop not null,
  -- squawk-ignore ban-drop-not-null
  alter column answer_at drop not null,
  -- squawk-ignore disallowed-unique-constraint
  add constraint agreements_answer unique (login, answer_event_id),
  -- squawk-ignore disallowed-unique-constraint
  add constraint agreements_decision unique (artifact_id, block_id, text_sha256, login),
  -- squawk-ignore constraint-missing-not-valid
  add constraint agreements_one_thing check (case when ask_id is not null
    then answer_event_id is not null and answer_at is not null and num_nonnulls(artifact_id, block_id, text_sha256, changed_version) = 0
    else num_nonnulls(answer_event_id, answer_at) = 0 and num_nonnulls(artifact_id, block_id, text_sha256, changed_version) = 4 end);
-- No statement of legion-envoy-v80.1.0 names these indexes.
-- squawk-ignore renaming-object
alter index answer_agreements_login_agreed rename to agreements_login_agreed;
-- squawk-ignore renaming-object
alter index answer_agreements_ask_login rename to agreements_ask_login;

-- The policies of answer_agreements came along with the name. They let nobody but a full member read an agreement that no
-- project holds, and the person who agreed may read it.
drop policy dispatch_row_security on agreements;
drop policy dispatch_other_roles on agreements;
drop policy dispatch_open_role on agreements;
create policy dispatch_row_security on "public"."agreements" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."agreements" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."agreements" to dispatch_open using (true) with check (true);

create view answer_agreements with (security_invoker = true) as
  select login, ask_id, answer_event_id, answer_at, agreed_at, token_id, session, project_key from agreements where ask_id is not null;

do $$ begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id, artifact_id, block_id, text_sha256, changed_version, owner, parties) on agreements to dispatch_reader;
    grant select (login, ask_id, answer_event_id, answer_at, agreed_at, token_id, session, project_key) on answer_agreements to dispatch_reader;
  end if;
end $$;

insert into key_fills (table_name, next_block, stale, filled, started_at, done_at, unsourced)
select 'agreements', next_block, stale, filled, started_at, done_at, unsourced from key_fills where table_name = 'answer_agreements';
insert into key_fills (table_name, done_at) values ('answer_agreements', now())
on conflict (table_name) do update set done_at = coalesce(key_fills.done_at, excluded.done_at);

create or replace function public.agreements_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.agreements%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_present boolean := false; source_fact_1_project text; source_fact_1_owner text; source_fact_1_parties text[];
source_1_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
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
    perform 1 from public.asks p where (p.id = t.ask_id) and ((p.issue_key is not null or p.project_key is not null or exists (select from public.artifacts place where place.id = p.artifact_id and place.owner is null))) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.ask_id) and ((p.issue_key is not null or p.project_key is not null or exists (select from public.artifacts place where place.id = p.artifact_id and place.owner is null))) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_1_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties where source_fact_1_present union all select 2 as place, (null::text)::text as project, ('person:' || t.login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.login)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.agreements_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "ask_id", "login", "owner", "parties", "project_key" on public.agreements for each row execute function public.agreements_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.agreements for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.agreements_row_security_stamp();
-- The triggers that the two statements above replace were its only callers.
-- squawk-ignore ban-drop-function
drop function public.answer_agreements_row_security_stamp();
create or replace function public.asks_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[]; passed bigint;
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.search_text_versions t, (select (new).*) p where t.kind = 'ask' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_text_versions', (coalesce(nullif(current_setting('dispatch.keys_passed_search_text_versions', true), ''), '0')::bigint + passed)::text, true);
end if;
if tg_op = 'INSERT' then
  perform 1 from public.embeddings t, (select (new).*) p where split_part(t.id, '#', 1) = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "subject_project" = t."subject_project" from (select (new).*) p where split_part(t.id, '#', 1) = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embeddings', (coalesce(nullif(current_setting('dispatch.keys_passed_embeddings', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.owner_key = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embedding_window_states', (coalesce(nullif(current_setting('dispatch.keys_passed_embedding_window_states', true), ''), '0')::bigint + passed)::text, true);
end if;
else
  if not (new.project_key is distinct from old.project_key or new.id is distinct from old.id or new.artifact_id is distinct from old.artifact_id or new.issue_key is distinct from old.issue_key) then return null; end if;
  if old.project_key is null and new.project_key is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
    if not (started && array['definitions', 'going_request_sources', 'search_text_versions', 'agreements', 'embeddings', 'ask_block_state', 'ask_block_texts', 'ask_blocks', 'ask_followers', 'ask_rewrites', 'embedding_window_states', 'going_events', 'item_person_mentions', 'push_waits', 'search_items', 'user_ask_snooze', 'user_threads', 'write_suggestions']) then return null; end if;
  end if;
  perform 1 from public.asks held where held.ctid = new.ctid for update;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id or new.artifact_id is distinct from old.artifact_id or new.issue_key is distinct from old.issue_key) then
  perform 1 from (select t.* from public.going_request_sources t, (select (new).*) p where t.kind = 'ask' and p.id::text = t.item_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id or new.artifact_id is distinct from old.artifact_id or new.issue_key is distinct from old.issue_key) then
  perform 1 from (select t.* from public.going_request_sources t, (select (old).*) p where t.kind = 'ask' and p.id::text = t.item_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'definitions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id or new.artifact_id is distinct from old.artifact_id or new.issue_key is distinct from old.issue_key) then
  perform 1 from public.definitions t, (select (new).*) p where p.id = t.ask_id order by t.id for update of t;
end if;
update public.definitions t set "subject_project" = t."subject_project" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_definitions', (coalesce(nullif(current_setting('dispatch.keys_passed_definitions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'definitions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id or new.artifact_id is distinct from old.artifact_id or new.issue_key is distinct from old.issue_key) then
  perform 1 from public.definitions t, (select (old).*) p where p.id = t.ask_id order by t.id for update of t;
end if;
update public.definitions t set "subject_project" = t."subject_project" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_definitions', (coalesce(nullif(current_setting('dispatch.keys_passed_definitions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.item_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_request_sources', (coalesce(nullif(current_setting('dispatch.keys_passed_going_request_sources', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.item_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_request_sources', (coalesce(nullif(current_setting('dispatch.keys_passed_going_request_sources', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id or new.artifact_id is distinct from old.artifact_id or new.issue_key is distinct from old.issue_key) then
  perform 1 from public.search_text_versions t, (select (new).*) p where t.kind = 'ask' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_text_versions', (coalesce(nullif(current_setting('dispatch.keys_passed_search_text_versions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id or new.artifact_id is distinct from old.artifact_id or new.issue_key is distinct from old.issue_key) then
  perform 1 from public.search_text_versions t, (select (old).*) p where t.kind = 'ask' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_text_versions', (coalesce(nullif(current_setting('dispatch.keys_passed_search_text_versions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'agreements' = any(started)) then
update public.agreements t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id and (p.issue_key is not null or p.project_key is not null or exists (select from public.artifacts place where place.id = p.artifact_id and place.owner is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_agreements', (coalesce(nullif(current_setting('dispatch.keys_passed_agreements', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.artifact_id is distinct from old.artifact_id or new.id is distinct from old.id or new.issue_key is distinct from old.issue_key or new.project_key is distinct from old.project_key) and (started is null or 'agreements' = any(started)) then
update public.agreements t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id and (p.issue_key is not null or p.project_key is not null or exists (select from public.artifacts place where place.id = p.artifact_id and place.owner is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_agreements', (coalesce(nullif(current_setting('dispatch.keys_passed_agreements', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id or new.artifact_id is distinct from old.artifact_id or new.issue_key is distinct from old.issue_key) then
  perform 1 from public.embeddings t, (select (new).*) p where split_part(t.id, '#', 1) = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "subject_project" = t."subject_project" from (select (new).*) p where split_part(t.id, '#', 1) = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embeddings', (coalesce(nullif(current_setting('dispatch.keys_passed_embeddings', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id or new.artifact_id is distinct from old.artifact_id or new.issue_key is distinct from old.issue_key) then
  perform 1 from public.embeddings t, (select (old).*) p where split_part(t.id, '#', 1) = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "subject_project" = t."subject_project" from (select (old).*) p where split_part(t.id, '#', 1) = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embeddings', (coalesce(nullif(current_setting('dispatch.keys_passed_embeddings', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'ask_block_state' = any(started)) then
update public.ask_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_block_state', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_block_state', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_state' = any(started)) then
update public.ask_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_block_state', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_block_state', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'ask_block_texts' = any(started)) then
update public.ask_block_texts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_block_texts', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_block_texts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_texts' = any(started)) then
update public.ask_block_texts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_block_texts', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_block_texts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'ask_blocks' = any(started)) then
update public.ask_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_blocks', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_blocks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_blocks' = any(started)) then
update public.ask_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_blocks', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_blocks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'ask_followers' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id or new.artifact_id is distinct from old.artifact_id or new.issue_key is distinct from old.issue_key) then
  perform 1 from public.ask_followers t, (select (new).*) p where p.id = t.ask_id order by t.ask_id, t.session_id for update of t;
end if;
update public.ask_followers t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_followers', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_followers', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_followers' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id or new.artifact_id is distinct from old.artifact_id or new.issue_key is distinct from old.issue_key) then
  perform 1 from public.ask_followers t, (select (old).*) p where p.id = t.ask_id order by t.ask_id, t.session_id for update of t;
end if;
update public.ask_followers t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_followers', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_followers', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'ask_rewrites' = any(started)) then
update public.ask_rewrites t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_rewrites', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_rewrites', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_rewrites' = any(started)) then
update public.ask_rewrites t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_rewrites', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_rewrites', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.owner_key = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embedding_window_states', (coalesce(nullif(current_setting('dispatch.keys_passed_embedding_window_states', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.owner_key = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embedding_window_states', (coalesce(nullif(current_setting('dispatch.keys_passed_embedding_window_states', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'ask' and p.id::text = (t.data ->> 'id');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_events', (coalesce(nullif(current_setting('dispatch.keys_passed_going_events', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'ask' and p.id::text = (t.data ->> 'id');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_events', (coalesce(nullif(current_setting('dispatch.keys_passed_going_events', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_item_person_mentions', (coalesce(nullif(current_setting('dispatch.keys_passed_item_person_mentions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_item_person_mentions', (coalesce(nullif(current_setting('dispatch.keys_passed_item_person_mentions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'push_waits' = any(started)) then
update public.push_waits t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_push_waits', (coalesce(nullif(current_setting('dispatch.keys_passed_push_waits', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'push_waits' = any(started)) then
update public.push_waits t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_push_waits', (coalesce(nullif(current_setting('dispatch.keys_passed_push_waits', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_items', (coalesce(nullif(current_setting('dispatch.keys_passed_search_items', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_items', (coalesce(nullif(current_setting('dispatch.keys_passed_search_items', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'user_ask_snooze' = any(started)) then
update public.user_ask_snooze t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_ask_snooze', (coalesce(nullif(current_setting('dispatch.keys_passed_user_ask_snooze', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_ask_snooze' = any(started)) then
update public.user_ask_snooze t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_ask_snooze', (coalesce(nullif(current_setting('dispatch.keys_passed_user_ask_snooze', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id = t.thread_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_threads', (coalesce(nullif(current_setting('dispatch.keys_passed_user_threads', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id = t.thread_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_threads', (coalesce(nullif(current_setting('dispatch.keys_passed_user_threads', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.source_ask_id) or (t.suggested_kind = 'ask' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.suggested_id collate "C" >= 'ask/' || p.id::text and t.suggested_id collate "C" < 'ask/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_write_suggestions', (coalesce(nullif(current_setting('dispatch.keys_passed_write_suggestions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.source_ask_id) or (t.suggested_kind = 'ask' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.suggested_id collate "C" >= 'ask/' || p.id::text and t.suggested_id collate "C" < 'ask/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_write_suggestions', (coalesce(nullif(current_setting('dispatch.keys_passed_write_suggestions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
return null;
end
$$;
revoke all on function public.asks_row_security_propagate() from public;

update agreements set project_key = project_key;
