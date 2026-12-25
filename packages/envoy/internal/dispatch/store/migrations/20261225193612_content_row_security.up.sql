-- Stored content keys are stamped and propagated in the writer transaction; request policies compare stored keys only.
-- Existing rows are filled in committed batches, with no key constraint before completion.
alter table "public"."agent_sessions" add column if not exists "project_key" text;
alter table "public"."agent_sessions" add column if not exists "owner" text;
alter table "public"."agent_sessions" add column if not exists "parties" text[];
create or replace function public.agent_sessions_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.agent_sessions; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, ('session:' || t.id)::text as owner, (array_remove(array['person:' || t.person], null))::text[] as parties  union all select 1 as place, (null::text)::text as project, ('session:' || t.id)::text as owner, (array(select distinct person from unnest(array[('session:' || t.id)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, ('session:' || t.id)::text as owner, (array_remove(array['person:' || t.person], null))::text[] as parties  union all select 1 as place, (null::text)::text as project, ('session:' || t.id)::text as owner, (array(select distinct person from unnest(array[('session:' || t.id)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.agent_sessions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.agent_sessions for each row execute function public.agent_sessions_row_security_stamp();
alter table only "public"."agent_sessions" enable row level security;
create policy dispatch_row_security on "public"."agent_sessions" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."agent_sessions" using (not (select public.dispatch_request_role()));
alter table "public"."answer_agreements" add column if not exists "project_key" text;
alter table "public"."answer_agreements" add column if not exists "owner" text;
alter table "public"."answer_agreements" add column if not exists "parties" text[];
alter table "public"."answer_agreements" add column if not exists "reader_person" text;
alter table "public"."answer_agreements" add column if not exists copied_reader_people text[];
create or replace function public.answer_agreements_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.answer_agreements; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.asks p where p.id = t.ask_id for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.answer_agreements_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.answer_agreements for each row execute function public.answer_agreements_row_security_stamp();
alter table only "public"."answer_agreements" enable row level security;
create policy dispatch_row_security on "public"."answer_agreements" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[])))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))));
create policy dispatch_other_roles on "public"."answer_agreements" using (not (select public.dispatch_request_role()));
alter table "public"."architecture_snapshots" add column if not exists "project_key" text;
alter table only "public"."architecture_snapshots" enable row level security;
create policy dispatch_row_security on "public"."architecture_snapshots" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."architecture_snapshots" using (not (select public.dispatch_request_role()));
alter table "public"."architecture_sources" add column if not exists "project_key" text;
alter table only "public"."architecture_sources" enable row level security;
create policy dispatch_row_security on "public"."architecture_sources" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."architecture_sources" using (not (select public.dispatch_request_role()));
alter table "public"."artifact_deletions" add column if not exists "project_key" text;
alter table "public"."artifact_deletions" add column if not exists "owner" text;
alter table "public"."artifact_deletions" add column if not exists "parties" text[];
create or replace function public.artifact_deletions_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.artifact_deletions; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.artifact_deletions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.artifact_deletions for each row execute function public.artifact_deletions_row_security_stamp();
alter table only "public"."artifact_deletions" enable row level security;
create policy dispatch_row_security on "public"."artifact_deletions" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."artifact_deletions" using (not (select public.dispatch_request_role()));
alter table "public"."artifact_retirements" add column if not exists "project_key" text;
alter table "public"."artifact_retirements" add column if not exists "owner" text;
alter table "public"."artifact_retirements" add column if not exists "parties" text[];
create or replace function public.artifact_retirements_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.artifact_retirements; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.artifact_retirements_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.artifact_retirements for each row execute function public.artifact_retirements_row_security_stamp();
alter table only "public"."artifact_retirements" enable row level security;
create policy dispatch_row_security on "public"."artifact_retirements" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."artifact_retirements" using (not (select public.dispatch_request_role()));
alter table "public"."artifact_reviews" add column if not exists "project_key" text;
alter table "public"."artifact_reviews" add column if not exists "owner" text;
alter table "public"."artifact_reviews" add column if not exists "parties" text[];
alter table "public"."artifact_reviews" add column if not exists writer_project text, add column if not exists writer_person text, add column if not exists writer_recorded boolean, add column if not exists writer_decides boolean, add column if not exists writer_project_known boolean, add column if not exists writer_origin text, add column if not exists recipient_project text;
create or replace function public.artifact_reviews_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.artifact_reviews; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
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
select * into writer from public.dispatch_writer_keys((t.actor)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text, (null::text)::text);
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := writer.writer_project;
  new.writer_project_known := writer.writer_project_known;
  new.recipient_project := writer.recipient_project;
end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.subject_project is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.subject_project is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from public.dispatch_writer_keys((t.actor)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text, (null::text)::text) writer union all select 2 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.subject_project is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.subject_project is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
return new;
end
$$;
revoke all on function public.artifact_reviews_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.artifact_reviews for each row execute function public.artifact_reviews_row_security_stamp();
alter table only "public"."artifact_reviews" enable row level security;
create policy dispatch_row_security on "public"."artifact_reviews" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."artifact_reviews" using (not (select public.dispatch_request_role()));
alter table "public"."artifact_version_counts" add column if not exists "project_key" text;
alter table "public"."artifact_version_counts" add column if not exists "owner" text;
alter table "public"."artifact_version_counts" add column if not exists "parties" text[];
create or replace function public.artifact_version_counts_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.artifact_version_counts; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.artifact_version_counts_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.artifact_version_counts for each row execute function public.artifact_version_counts_row_security_stamp();
alter table only "public"."artifact_version_counts" enable row level security;
create policy dispatch_row_security on "public"."artifact_version_counts" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."artifact_version_counts" using (not (select public.dispatch_request_role()));
alter table "public"."artifact_version_forms" add column if not exists "project_key" text;
alter table "public"."artifact_version_forms" add column if not exists "owner" text;
alter table "public"."artifact_version_forms" add column if not exists "parties" text[];
create or replace function public.artifact_version_forms_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.artifact_version_forms; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifact_versions p where p.id = t.version_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifact_versions p where p.id = t.version_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifact_versions p where p.id = t.version_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.artifact_version_forms_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.artifact_version_forms for each row execute function public.artifact_version_forms_row_security_stamp();
alter table only "public"."artifact_version_forms" enable row level security;
create policy dispatch_row_security on "public"."artifact_version_forms" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."artifact_version_forms" using (not (select public.dispatch_request_role()));
alter table "public"."artifact_versions" add column if not exists "project_key" text;
alter table "public"."artifact_versions" add column if not exists "owner" text;
alter table "public"."artifact_versions" add column if not exists "parties" text[];
alter table "public"."artifact_versions" add column if not exists writer_project text, add column if not exists writer_person text, add column if not exists writer_recorded boolean, add column if not exists writer_decides boolean, add column if not exists writer_project_known boolean, add column if not exists writer_origin text, add column if not exists recipient_project text;
create or replace function public.artifact_versions_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.artifact_versions; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := (new.authors is distinct from old.authors or new.markdown is distinct from old.markdown or new.content is distinct from old.content or new.artifact_id is distinct from old.artifact_id or new.number is distinct from old.number); copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
if tg_op = 'INSERT' or replacing then
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.authors -> -1)->>'project';
    new.writer_person := case when (t.authors -> -1)->>'kind' = 'user' then (t.authors -> -1)->>'id' end;
    new.writer_recorded := false;
  end if;
end if;
t := new;
select * into writer from public.dispatch_writer_keys((t.authors -> -1)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), ((select 'session:' || file.session_id from public.artifacts file where file.id = t.artifact_id))::text, (null::text)::text);
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := writer.writer_project;
  new.writer_project_known := writer.writer_project_known;
  new.recipient_project := writer.recipient_project;
end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.subject_project is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.subject_project is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from public.dispatch_writer_keys((t.authors -> -1)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), ((select 'session:' || file.session_id from public.artifacts file where file.id = t.artifact_id))::text, (null::text)::text) writer union all select 2 as place, (null::text)::text as project, ((select 'session:' || file.session_id from public.artifacts file where file.id = t.artifact_id))::text as owner, (array(select distinct person from unnest(array[((select 'session:' || file.session_id from public.artifacts file where file.id = t.artifact_id))::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.subject_project is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.subject_project is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (null::text)::text as project, ((select 'session:' || file.session_id from public.artifacts file where file.id = t.artifact_id))::text as owner, (array(select distinct person from unnest(array[((select 'session:' || file.session_id from public.artifacts file where file.id = t.artifact_id))::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
return new;
end
$$;
revoke all on function public.artifact_versions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.artifact_versions for each row execute function public.artifact_versions_row_security_stamp();
alter table only "public"."artifact_versions" enable row level security;
create policy dispatch_row_security on "public"."artifact_versions" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."artifact_versions" using (not (select public.dispatch_request_role()));
alter table "public"."artifacts" add column if not exists "subject_project" text;
alter table "public"."artifacts" add column if not exists "owner" text;
alter table "public"."artifacts" add column if not exists "parties" text[];
alter table "public"."artifacts" add column if not exists writer_project text, add column if not exists writer_person text, add column if not exists writer_recorded boolean, add column if not exists writer_decides boolean, add column if not exists writer_project_known boolean, add column if not exists writer_origin text, add column if not exists recipient_project text;
create or replace function public.artifacts_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.artifacts; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := (new.created_by is distinct from old.created_by or new.name is distinct from old.name or new.session_id is distinct from old.session_id or new.project_key is distinct from old.project_key or new.issue_key is distinct from old.issue_key); copy_replacing := false; was_unfilled := old.subject_project is null and old.owner is null; end if;
t := new;
if tg_op = 'INSERT' or replacing then
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.created_by)->>'project';
    new.writer_person := case when (t.created_by)->>'kind' = 'user' then (t.created_by)->>'id' end;
    new.writer_recorded := false;
  end if;
end if;
t := new;
select * into writer from public.dispatch_writer_keys((t.created_by)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), ('session:' || t.session_id)::text, (null::text)::text);
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := writer.writer_project;
  new.writer_project_known := writer.writer_project_known;
  new.recipient_project := writer.recipient_project;
end if;
t := new;
perform 1 from public.projects p where p.key = t.project_key for key share;
perform 1 from public.artifact_versions p where p.artifact_id = t.id and p.number = (select max(newest.number) from public.artifact_versions newest where newest.artifact_id = t.id) for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (case when p.key is null and null::text is null then null::boolean else false end)::boolean as writer_decides, (case when p.key is null and null::text is null then 'unknown' else 'parent' end)::text as writer_origin from public.projects p where p.key = t.project_key union all select 1 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.project_key is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifact_versions p where p.artifact_id = t.id and p.number = (select max(newest.number) from public.artifact_versions newest where newest.artifact_id = t.id) union all select 2 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from public.dispatch_writer_keys((t.created_by)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), ('session:' || t.session_id)::text, (null::text)::text) writer union all select 3 as place, (null::text)::text as project, ('session:' || t.session_id)::text as owner, (array(select distinct person from unnest(array[('session:' || t.session_id)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (case when p.key is null and null::text is null then null::boolean else false end)::boolean as writer_decides, (case when p.key is null and null::text is null then 'unknown' else 'parent' end)::text as writer_origin from public.projects p where p.key = t.project_key union all select 1 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.project_key is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifact_versions p where p.artifact_id = t.id and p.number = (select max(newest.number) from public.artifact_versions newest where newest.artifact_id = t.id) union all select 2 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 3 as place, (null::text)::text as project, ('session:' || t.session_id)::text as owner, (array(select distinct person from unnest(array[('session:' || t.session_id)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
return new;
end
$$;
revoke all on function public.artifacts_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.artifacts for each row execute function public.artifacts_row_security_stamp();
alter table only "public"."artifacts" enable row level security;
create policy dispatch_row_security on "public"."artifacts" to dispatch_app using (("subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("subject_project" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("subject_project" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."artifacts" using (not (select public.dispatch_request_role()));
alter table "public"."ask_block_state" add column if not exists "project_key" text;
alter table "public"."ask_block_state" add column if not exists "owner" text;
alter table "public"."ask_block_state" add column if not exists "parties" text[];
alter table "public"."ask_block_state" add column if not exists "reader_person" text;
alter table "public"."ask_block_state" add column if not exists copied_reader_people text[];
create or replace function public.ask_block_state_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.ask_block_state; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.asks p where p.id = t.ask_id for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.ask_block_state_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.ask_block_state for each row execute function public.ask_block_state_row_security_stamp();
alter table only "public"."ask_block_state" enable row level security;
create policy dispatch_row_security on "public"."ask_block_state" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[])))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))));
create policy dispatch_other_roles on "public"."ask_block_state" using (not (select public.dispatch_request_role()));
alter table "public"."ask_block_texts" add column if not exists "project_key" text;
alter table "public"."ask_block_texts" add column if not exists "owner" text;
alter table "public"."ask_block_texts" add column if not exists "parties" text[];
alter table "public"."ask_block_texts" add column if not exists "reader_person" text;
alter table "public"."ask_block_texts" add column if not exists copied_reader_people text[];
create or replace function public.ask_block_texts_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.ask_block_texts; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.asks p where p.id = t.ask_id for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.ask_block_texts_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.ask_block_texts for each row execute function public.ask_block_texts_row_security_stamp();
alter table only "public"."ask_block_texts" enable row level security;
create policy dispatch_row_security on "public"."ask_block_texts" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[])))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))));
create policy dispatch_other_roles on "public"."ask_block_texts" using (not (select public.dispatch_request_role()));
alter table "public"."ask_blocks" add column if not exists "project_key" text;
alter table "public"."ask_blocks" add column if not exists "owner" text;
alter table "public"."ask_blocks" add column if not exists "parties" text[];
alter table "public"."ask_blocks" add column if not exists "reader_person" text;
alter table "public"."ask_blocks" add column if not exists copied_reader_people text[];
create or replace function public.ask_blocks_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.ask_blocks; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.asks p where p.id = t.ask_id for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.ask_blocks_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.ask_blocks for each row execute function public.ask_blocks_row_security_stamp();
alter table only "public"."ask_blocks" enable row level security;
create policy dispatch_row_security on "public"."ask_blocks" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[])))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))));
create policy dispatch_other_roles on "public"."ask_blocks" using (not (select public.dispatch_request_role()));
alter table "public"."ask_followers" add column if not exists "project_key" text;
alter table "public"."ask_followers" add column if not exists "owner" text;
alter table "public"."ask_followers" add column if not exists "parties" text[];
alter table "public"."ask_followers" add column if not exists "reader_person" text;
alter table "public"."ask_followers" add column if not exists copied_reader_people text[];
create or replace function public.ask_followers_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.ask_followers; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.asks p where p.id = t.ask_id for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.ask_followers_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.ask_followers for each row execute function public.ask_followers_row_security_stamp();
alter table only "public"."ask_followers" enable row level security;
create policy dispatch_row_security on "public"."ask_followers" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[])))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))));
create policy dispatch_other_roles on "public"."ask_followers" using (not (select public.dispatch_request_role()));
alter table "public"."ask_rewrites" add column if not exists "project_key" text;
alter table "public"."ask_rewrites" add column if not exists "owner" text;
alter table "public"."ask_rewrites" add column if not exists "parties" text[];
alter table "public"."ask_rewrites" add column if not exists "reader_person" text;
alter table "public"."ask_rewrites" add column if not exists copied_reader_people text[];
create or replace function public.ask_rewrites_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.ask_rewrites; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.asks p where p.id = t.ask_id for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.ask_rewrites_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.ask_rewrites for each row execute function public.ask_rewrites_row_security_stamp();
alter table only "public"."ask_rewrites" enable row level security;
create policy dispatch_row_security on "public"."ask_rewrites" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[])))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))));
create policy dispatch_other_roles on "public"."ask_rewrites" using (not (select public.dispatch_request_role()));
alter table "public"."asks" add column if not exists "project_key" text;
alter table "public"."asks" add column if not exists "owner" text;
alter table "public"."asks" add column if not exists "parties" text[];
alter table "public"."asks" add column if not exists "reader_person" text;
alter table "public"."asks" add column if not exists writer_project text, add column if not exists writer_person text, add column if not exists writer_recorded boolean, add column if not exists writer_decides boolean, add column if not exists writer_project_known boolean, add column if not exists writer_origin text, add column if not exists recipient_project text;
alter table "public"."asks" add column if not exists copied_reader_people text[];
create or replace function public.asks_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.asks; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := (new.author is distinct from old.author or new.question is distinct from old.question or new.options is distinct from old.options or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id); copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
if tg_op = 'INSERT' or replacing then
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.author)->>'project';
    new.writer_person := case when (t.author)->>'kind' = 'user' then (t.author)->>'id' end;
    new.writer_recorded := false;
  end if;
end if;
t := new;
select * into writer from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (null::text)::text);
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := writer.writer_project;
  new.writer_project_known := writer.writer_project_known;
  new.recipient_project := writer.recipient_project;
end if;
if replacing then new.previous_project_key := old.project_key; new.previous_parties := old.parties; end if;
t := new;
if (tg_op = 'INSERT' or replacing) and (t.issue_key is not null) and not exists (select from public.issues p where p.key = t.issue_key) then
  raise exception 'the named parent of asks is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.issues p where p.key = t.issue_key for key share;
perform 1 from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null union all select t.reader_person as person where t.reader_person is not null union all select coalesce(nullif(public.user_threads_login(p.made_by ->> 'owner'), ''), case when p.made_by ->> 'kind' = 'user' then public.user_threads_login(p.made_by ->> 'id') end, '') as person from public.graph_nodes p where p.kind = 'ask' and p.id = t.id::text and p.visibility = 'author') readers) as key_reader_person, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (case when p.project_key is null and null::text is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and null::text is null then 'unknown' else 'parent' end)::text as writer_origin from public.issues p where p.key = t.issue_key union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.subject_project is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.subject_project is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null union all select 2 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (null::text)::text) writer union all select 3 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person union all select t.reader_person as person where t.reader_person is not null union all select coalesce(nullif(public.user_threads_login(p.made_by ->> 'owner'), ''), case when p.made_by ->> 'kind' = 'user' then public.user_threads_login(p.made_by ->> 'id') end, '') as person from public.graph_nodes p where p.kind = 'ask' and p.id = t.id::text and p.visibility = 'author') readers) as key_reader_person, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (case when p.project_key is null and null::text is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and null::text is null then 'unknown' else 'parent' end)::text as writer_origin from public.issues p where p.key = t.issue_key union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.subject_project is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.subject_project is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null union all select 2 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 3 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.reader_person := k.key_reader_person;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
return new;
end
$$;
revoke all on function public.asks_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.asks for each row execute function public.asks_row_security_stamp();
alter table only "public"."asks" enable row level security;
create policy dispatch_row_security on "public"."asks" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[])))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))));
create policy dispatch_other_roles on "public"."asks" using (not (select public.dispatch_request_role()));
alter table only "public"."block_grammar_owed" enable row level security;
create policy dispatch_row_security on "public"."block_grammar_owed" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."block_grammar_owed" using (not (select public.dispatch_request_role()));
alter table "public"."broadcasts" add column if not exists "project_key" text;
alter table "public"."broadcasts" add column if not exists "owner" text;
alter table "public"."broadcasts" add column if not exists "parties" text[];
alter table "public"."broadcasts" add column if not exists "target_project_keys" text[];
alter table "public"."broadcasts" add column if not exists "target_owner_required" boolean;
alter table "public"."broadcasts" add column if not exists "target_parties" text[];
alter table "public"."broadcasts" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."broadcasts" add column if not exists writer_project text, add column if not exists writer_person text, add column if not exists writer_recorded boolean, add column if not exists writer_decides boolean, add column if not exists writer_project_known boolean, add column if not exists writer_origin text, add column if not exists recipient_project text;
create or replace function public.broadcasts_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.broadcasts; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := (new.author is distinct from old.author or new.body is distinct from old.body); copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if tg_op = 'INSERT' or replacing then
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.author)->>'project';
    new.writer_person := case when (t.author)->>'kind' = 'user' then (t.author)->>'id' end;
    new.writer_recorded := false;
  end if;
end if;
t := new;
select * into writer from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (null::text)::text);
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := writer.writer_project;
  new.writer_project_known := writer.writer_project_known;
  new.recipient_project := writer.recipient_project;
end if;
t := new;
perform 1 from public.messages p where p.broadcast_id = t.id for key share;
perform 1 from public.messages p where p.broadcast_id = t.id for key share;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (true) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select p.project_key as project from public.messages p where p.broadcast_id = t.id union all select unnest(p.target_project_keys) as project from public.messages p where p.broadcast_id = t.id) copied where project is not null and project <> '' order by project);
  if not (not exists (select from public.messages p where (p.broadcast_id = t.id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.broadcast_id = t.id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (true) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from public.messages p where p.broadcast_id = t.id and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.messages p where p.broadcast_id = t.id and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select p.parties as parties from public.messages p where p.broadcast_id = t.id and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.messages p where p.broadcast_id = t.id and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select p.parties as parties from public.messages p where p.broadcast_id = t.id and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.messages p where p.broadcast_id = t.id and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.messages p where (p.broadcast_id = t.id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.broadcast_id = t.id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select p.project_key as project from public.messages p where p.broadcast_id = t.id union all select unnest(p.target_project_keys) as project from public.messages p where p.broadcast_id = t.id) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.messages p where p.broadcast_id = t.id and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.messages p where p.broadcast_id = t.id and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.messages p where p.broadcast_id = t.id and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.messages p where p.broadcast_id = t.id and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.messages p where p.broadcast_id = t.id and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.messages p where p.broadcast_id = t.id and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (null::text)::text) writer union all select 1 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.messages p where (p.broadcast_id = t.id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.broadcast_id = t.id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 1 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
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
revoke all on function public.broadcasts_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.broadcasts for each row execute function public.broadcasts_row_security_stamp();
alter table only "public"."broadcasts" enable row level security;
create policy dispatch_row_security on "public"."broadcasts" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."broadcasts" using (not (select public.dispatch_request_role()));
alter table "public"."check_result_retractions" add column if not exists "project_key" text;
alter table "public"."check_result_retractions" add column if not exists "target_project_keys" text[];
alter table "public"."check_result_retractions" add column if not exists "target_owner_required" boolean;
alter table "public"."check_result_retractions" add column if not exists "target_parties" text[];
alter table "public"."check_result_retractions" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
create or replace function public.check_result_retractions_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.check_result_retractions; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing) and (true) and not exists (select from public.check_results p where p.id = t.result_id) then
  raise exception 'the named parent of check_result_retractions is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.check_results p where p.id = t.result_id for key share;
perform 1 from public.check_results p where p.id = t.result_id for key share;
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
select * into k from (select home.project as key_project_key, case when not (not exists (select from public.check_results p where (p.id = t.result_id) and ((p.project_key is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.check_results p where p.id = t.result_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.check_results p where p.id = t.result_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.check_results p where p.id = t.result_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.check_results p where p.id = t.result_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.check_results p where p.id = t.result_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when not (not exists (select from public.check_results p where (p.id = t.result_id) and ((p.project_key is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.check_results p where p.id = t.result_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.check_results p where p.id = t.result_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.check_results p where p.id = t.result_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.check_results p where p.id = t.result_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.check_results p where p.id = t.result_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.check_result_retractions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.check_result_retractions for each row execute function public.check_result_retractions_row_security_stamp();
alter table only "public"."check_result_retractions" enable row level security;
create policy dispatch_row_security on "public"."check_result_retractions" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."check_result_retractions" using (not (select public.dispatch_request_role()));
alter table "public"."check_results" add column if not exists "project_key" text;
alter table "public"."check_results" add column if not exists "target_project_keys" text[];
alter table "public"."check_results" add column if not exists "target_owner_required" boolean;
alter table "public"."check_results" add column if not exists "target_parties" text[];
alter table "public"."check_results" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
create or replace function public.check_results_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.check_results; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing) and (t.issue_key is not null) and not exists (select from public.issues p where p.key = t.issue_key) then
  raise exception 'the named parent of check_results is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.issues p where p.key = t.issue_key for key share;
if (tg_op = 'INSERT' or replacing) and (t.check_issue_key is not null) and not exists (select from public.issues p where p.key = t.check_issue_key) then
  raise exception 'the named parent of check_results is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.issues p where p.key = t.check_issue_key for key share;
if (tg_op = 'INSERT' or replacing) and (t.check_artifact_id is not null) and not exists (select from public.artifacts p where p.id = t.check_artifact_id) then
  raise exception 'the named parent of check_results is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.artifacts p where p.id = t.check_artifact_id for key share;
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
select * into k from (select home.project as key_project_key, case when not (not exists (select from public.issues p where (p.key = t.check_issue_key) and (p.project_key is null)) and not exists (select from public.artifacts p where (p.id = t.check_artifact_id) and (p.subject_project is null and p.owner is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select p.project_key as project from public.issues p where p.key = t.check_issue_key union all select p.subject_project as project from public.artifacts p where p.id = t.check_artifact_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when not (not exists (select from public.issues p where (p.key = t.check_issue_key) and (p.project_key is null)) and not exists (select from public.artifacts p where (p.id = t.check_artifact_id) and (p.subject_project is null and p.owner is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select p.project_key as project from public.issues p where p.key = t.check_issue_key union all select p.subject_project as project from public.artifacts p where p.id = t.check_artifact_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.check_results_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.check_results for each row execute function public.check_results_row_security_stamp();
alter table only "public"."check_results" enable row level security;
create policy dispatch_row_security on "public"."check_results" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."check_results" using (not (select public.dispatch_request_role()));
alter table "public"."check_state_serials" add column if not exists "project_key" text;
create or replace function public.check_state_serials_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.check_state_serials; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
perform 1 from public.issues p where p.key = t.issue_key for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.check_state_serials_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.check_state_serials for each row execute function public.check_state_serials_row_security_stamp();
alter table only "public"."check_state_serials" enable row level security;
create policy dispatch_row_security on "public"."check_state_serials" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."check_state_serials" using (not (select public.dispatch_request_role()));
alter table "public"."check_state_sets" add column if not exists "project_key" text;
alter table "public"."check_state_sets" add column if not exists "target_project_key" text;
alter table "public"."check_state_sets" add column if not exists "target_owner_required" boolean;
alter table "public"."check_state_sets" add column if not exists "target_parties" text[];
alter table "public"."check_state_sets" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
create or replace function public.check_state_sets_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.check_state_sets; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null) or old.target_project_key is null; end if;
t := new;
perform 1 from public.issues p where p.key = t.issue_key for key share;
perform 1 from public.artifacts p where p.id = t.check_artifact_id for key share;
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
select * into k from (select home.project as key_project_key, case when not (not exists (select from public.artifacts p where (p.id = t.check_artifact_id) and (p.subject_project is null and p.owner is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select p.subject_project as project from public.artifacts p where p.id = t.check_artifact_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when not (not exists (select from public.artifacts p where (p.id = t.check_artifact_id) and (p.subject_project is null and p.owner is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select p.subject_project as project from public.artifacts p where p.id = t.check_artifact_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.target_project_key := k.key_target_project_key;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.check_state_sets_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.check_state_sets for each row execute function public.check_state_sets_row_security_stamp();
alter table only "public"."check_state_sets" enable row level security;
create policy dispatch_row_security on "public"."check_state_sets" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))) and (("target_project_key" = '' or "target_project_key" = any(((select public.dispatch_viewer_projects()))::text[])) or ("target_project_key" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))) and (("target_project_key" = '' or "target_project_key" = any(((select public.dispatch_viewer_projects()))::text[])) or ("target_project_key" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."check_state_sets" using (not (select public.dispatch_request_role()));
alter table "public"."check_states" add column if not exists "project_key" text;
alter table "public"."check_states" add column if not exists "target_project_key" text;
alter table "public"."check_states" add column if not exists "target_owner_required" boolean;
alter table "public"."check_states" add column if not exists "target_parties" text[];
alter table "public"."check_states" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
create or replace function public.check_states_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.check_states; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null) or old.target_project_key is null; end if;
t := new;
perform 1 from public.issues p where p.key = t.issue_key for key share;
perform 1 from public.artifacts p where p.id = t.check_artifact_id for key share;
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
select * into k from (select home.project as key_project_key, case when not (not exists (select from public.artifacts p where (p.id = t.check_artifact_id) and (p.subject_project is null and p.owner is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select p.subject_project as project from public.artifacts p where p.id = t.check_artifact_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when not (not exists (select from public.artifacts p where (p.id = t.check_artifact_id) and (p.subject_project is null and p.owner is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text else coalesce((select targets.project from (select p.subject_project as project from public.artifacts p where p.id = t.check_artifact_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project limit 1), '') end as key_target_project_key, exists(select from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.parties as parties from public.artifacts p where p.id = t.check_artifact_id and p.subject_project is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.target_project_key := k.key_target_project_key;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.check_states_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.check_states for each row execute function public.check_states_row_security_stamp();
alter table only "public"."check_states" enable row level security;
create policy dispatch_row_security on "public"."check_states" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))) and (("target_project_key" = '' or "target_project_key" = any(((select public.dispatch_viewer_projects()))::text[])) or ("target_project_key" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))) and (("target_project_key" = '' or "target_project_key" = any(((select public.dispatch_viewer_projects()))::text[])) or ("target_project_key" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."check_states" using (not (select public.dispatch_request_role()));
alter table only "public"."check_states_owed" enable row level security;
create policy dispatch_row_security on "public"."check_states_owed" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."check_states_owed" using (not (select public.dispatch_request_role()));
alter table "public"."comment_block_state" add column if not exists "project_key" text;
alter table "public"."comment_block_state" add column if not exists "owner" text;
alter table "public"."comment_block_state" add column if not exists "parties" text[];
alter table "public"."comment_block_state" add column if not exists "target_project_keys" text[];
alter table "public"."comment_block_state" add column if not exists "target_owner_required" boolean;
alter table "public"."comment_block_state" add column if not exists "target_parties" text[];
alter table "public"."comment_block_state" add column if not exists "reader_person" text;
alter table "public"."comment_block_state" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."comment_block_state" add column if not exists copied_reader_people text[];
create or replace function public.comment_block_state_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.comment_block_state; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.comments p where p.id = t.comment_id for key share;
perform 1 from public.comments p where p.id = t.comment_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id) homes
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
revoke all on function public.comment_block_state_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.comment_block_state for each row execute function public.comment_block_state_row_security_stamp();
alter table only "public"."comment_block_state" enable row level security;
create policy dispatch_row_security on "public"."comment_block_state" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."comment_block_state" using (not (select public.dispatch_request_role()));
alter table "public"."comment_block_texts" add column if not exists "project_key" text;
alter table "public"."comment_block_texts" add column if not exists "owner" text;
alter table "public"."comment_block_texts" add column if not exists "parties" text[];
alter table "public"."comment_block_texts" add column if not exists "target_project_keys" text[];
alter table "public"."comment_block_texts" add column if not exists "target_owner_required" boolean;
alter table "public"."comment_block_texts" add column if not exists "target_parties" text[];
alter table "public"."comment_block_texts" add column if not exists "reader_person" text;
alter table "public"."comment_block_texts" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."comment_block_texts" add column if not exists copied_reader_people text[];
create or replace function public.comment_block_texts_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.comment_block_texts; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.comments p where p.id = t.comment_id for key share;
perform 1 from public.comments p where p.id = t.comment_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id) homes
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
revoke all on function public.comment_block_texts_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.comment_block_texts for each row execute function public.comment_block_texts_row_security_stamp();
alter table only "public"."comment_block_texts" enable row level security;
create policy dispatch_row_security on "public"."comment_block_texts" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."comment_block_texts" using (not (select public.dispatch_request_role()));
alter table "public"."comment_blocks" add column if not exists "project_key" text;
alter table "public"."comment_blocks" add column if not exists "owner" text;
alter table "public"."comment_blocks" add column if not exists "parties" text[];
alter table "public"."comment_blocks" add column if not exists "target_project_keys" text[];
alter table "public"."comment_blocks" add column if not exists "target_owner_required" boolean;
alter table "public"."comment_blocks" add column if not exists "target_parties" text[];
alter table "public"."comment_blocks" add column if not exists "reader_person" text;
alter table "public"."comment_blocks" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."comment_blocks" add column if not exists copied_reader_people text[];
create or replace function public.comment_blocks_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.comment_blocks; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.comments p where p.id = t.comment_id for key share;
perform 1 from public.comments p where p.id = t.comment_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id) homes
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
revoke all on function public.comment_blocks_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.comment_blocks for each row execute function public.comment_blocks_row_security_stamp();
alter table only "public"."comment_blocks" enable row level security;
create policy dispatch_row_security on "public"."comment_blocks" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."comment_blocks" using (not (select public.dispatch_request_role()));
alter table "public"."comment_deliveries" add column if not exists "project_key" text;
alter table "public"."comment_deliveries" add column if not exists "owner" text;
alter table "public"."comment_deliveries" add column if not exists "parties" text[];
alter table "public"."comment_deliveries" add column if not exists "target_project_keys" text[];
alter table "public"."comment_deliveries" add column if not exists "target_owner_required" boolean;
alter table "public"."comment_deliveries" add column if not exists "target_parties" text[];
alter table "public"."comment_deliveries" add column if not exists "reader_person" text;
alter table "public"."comment_deliveries" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."comment_deliveries" add column if not exists copied_reader_people text[];
create or replace function public.comment_deliveries_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.comment_deliveries; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := (new.comment_id is distinct from old.comment_id); copy_replacing := (new.comment_id is distinct from old.comment_id); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.comments p where p.id = t.comment_id for key share;
perform 1 from public.comments p where p.id = t.comment_id for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id) copied where project is not null and project <> '' order by project);
  if not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if new.error is not null then
  if tg_op = 'INSERT' or new.error is distinct from old.error or new.error_author is distinct from old.error_author then
    new.copied_project_keys := coalesce((select array_agg(distinct project order by project) from unnest(new.copied_project_keys || array[coalesce(public.dispatch_viewer_project(), new.error_author->>'project', (select held.project_key from public.agent_sessions held where new.error_author->>'kind' = 'session' and held.id = new.error_author->>'id' and held.placed_by_broker), '')]) project where project is distinct from ''), '{}');
    t := new;
  end if;
end if;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person union all select person from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties ) homes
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
revoke all on function public.comment_deliveries_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.comment_deliveries for each row execute function public.comment_deliveries_row_security_stamp();
alter table only "public"."comment_deliveries" enable row level security;
create policy dispatch_row_security on "public"."comment_deliveries" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."comment_deliveries" using (not (select public.dispatch_request_role()));
alter table "public"."comment_fallback_copies" add column if not exists "project_key" text;
alter table "public"."comment_fallback_copies" add column if not exists "owner" text;
alter table "public"."comment_fallback_copies" add column if not exists "parties" text[];
alter table "public"."comment_fallback_copies" add column if not exists "target_project_keys" text[];
alter table "public"."comment_fallback_copies" add column if not exists "target_owner_required" boolean;
alter table "public"."comment_fallback_copies" add column if not exists "target_parties" text[];
alter table "public"."comment_fallback_copies" add column if not exists "reader_person" text;
alter table "public"."comment_fallback_copies" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."comment_fallback_copies" add column if not exists copied_reader_people text[];
create or replace function public.comment_fallback_copies_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.comment_fallback_copies; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.comments p where p.id = t.comment_id for key share;
perform 1 from public.comments p where p.id = t.comment_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id) homes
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
revoke all on function public.comment_fallback_copies_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.comment_fallback_copies for each row execute function public.comment_fallback_copies_row_security_stamp();
alter table only "public"."comment_fallback_copies" enable row level security;
create policy dispatch_row_security on "public"."comment_fallback_copies" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."comment_fallback_copies" using (not (select public.dispatch_request_role()));
alter table "public"."comment_list_marks" add column if not exists "project_key" text;
alter table "public"."comment_list_marks" add column if not exists "owner" text;
alter table "public"."comment_list_marks" add column if not exists "parties" text[];
alter table "public"."comment_list_marks" add column if not exists "target_project_keys" text[];
alter table "public"."comment_list_marks" add column if not exists "target_owner_required" boolean;
alter table "public"."comment_list_marks" add column if not exists "target_parties" text[];
alter table "public"."comment_list_marks" add column if not exists "reader_person" text;
alter table "public"."comment_list_marks" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."comment_list_marks" add column if not exists copied_reader_people text[];
create or replace function public.comment_list_marks_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.comment_list_marks; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.comments p where p.id = t.comment_id for key share;
perform 1 from public.comments p where p.id = t.comment_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id) homes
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
revoke all on function public.comment_list_marks_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.comment_list_marks for each row execute function public.comment_list_marks_row_security_stamp();
alter table only "public"."comment_list_marks" enable row level security;
create policy dispatch_row_security on "public"."comment_list_marks" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."comment_list_marks" using (not (select public.dispatch_request_role()));
alter table "public"."comment_mentions" add column if not exists "project_key" text;
alter table "public"."comment_mentions" add column if not exists "owner" text;
alter table "public"."comment_mentions" add column if not exists "parties" text[];
alter table "public"."comment_mentions" add column if not exists "target_project_keys" text[];
alter table "public"."comment_mentions" add column if not exists "target_owner_required" boolean;
alter table "public"."comment_mentions" add column if not exists "target_parties" text[];
alter table "public"."comment_mentions" add column if not exists "reader_person" text;
alter table "public"."comment_mentions" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."comment_mentions" add column if not exists copied_reader_people text[];
create or replace function public.comment_mentions_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.comment_mentions; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.comments p where p.id = t.comment_id for key share;
perform 1 from public.comments p where p.id = t.comment_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id) homes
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
revoke all on function public.comment_mentions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.comment_mentions for each row execute function public.comment_mentions_row_security_stamp();
alter table only "public"."comment_mentions" enable row level security;
create policy dispatch_row_security on "public"."comment_mentions" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."comment_mentions" using (not (select public.dispatch_request_role()));
alter table "public"."comment_thread_follows" add column if not exists "project_key" text;
alter table "public"."comment_thread_follows" add column if not exists "owner" text;
alter table "public"."comment_thread_follows" add column if not exists "parties" text[];
alter table "public"."comment_thread_follows" add column if not exists "target_project_keys" text[];
alter table "public"."comment_thread_follows" add column if not exists "target_owner_required" boolean;
alter table "public"."comment_thread_follows" add column if not exists "target_parties" text[];
alter table "public"."comment_thread_follows" add column if not exists "reader_person" text;
alter table "public"."comment_thread_follows" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."comment_thread_follows" add column if not exists copied_reader_people text[];
create or replace function public.comment_thread_follows_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.comment_thread_follows; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.comments p where p.id = t.comment_id for key share;
perform 1 from public.comments p where p.id = t.comment_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id) homes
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
revoke all on function public.comment_thread_follows_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.comment_thread_follows for each row execute function public.comment_thread_follows_row_security_stamp();
alter table only "public"."comment_thread_follows" enable row level security;
create policy dispatch_row_security on "public"."comment_thread_follows" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."comment_thread_follows" using (not (select public.dispatch_request_role()));
alter table "public"."comment_watermarks" add column if not exists "project_key" text;
alter table "public"."comment_watermarks" add column if not exists "owner" text;
alter table "public"."comment_watermarks" add column if not exists "parties" text[];
create or replace function public.comment_watermarks_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.comment_watermarks; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.issues p where p.key = t.issue_key for key share;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.comment_watermarks_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.comment_watermarks for each row execute function public.comment_watermarks_row_security_stamp();
alter table only "public"."comment_watermarks" enable row level security;
create policy dispatch_row_security on "public"."comment_watermarks" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."comment_watermarks" using (not (select public.dispatch_request_role()));
alter table "public"."comments" add column if not exists "project_key" text;
alter table "public"."comments" add column if not exists "owner" text;
alter table "public"."comments" add column if not exists "parties" text[];
alter table "public"."comments" add column if not exists "target_project_keys" text[];
alter table "public"."comments" add column if not exists "target_owner_required" boolean;
alter table "public"."comments" add column if not exists "target_parties" text[];
alter table "public"."comments" add column if not exists "reader_person" text;
alter table "public"."comments" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."comments" add column if not exists writer_project text, add column if not exists writer_person text, add column if not exists writer_recorded boolean, add column if not exists writer_decides boolean, add column if not exists writer_project_known boolean, add column if not exists writer_origin text, add column if not exists recipient_project text;
alter table "public"."comments" add column if not exists copied_reader_people text[];
create or replace function public.comments_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.comments; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := (new.author is distinct from old.author or new.body is distinct from old.body or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id or new.answers is distinct from old.answers or new.reply_to is distinct from old.reply_to or new.ask_id is distinct from old.ask_id or new.replies_to_quote is distinct from old.replies_to_quote or new.replies_to_block is distinct from old.replies_to_block); copy_replacing := (new.answers is distinct from old.answers or new.reply_to is distinct from old.reply_to or new.ask_id is distinct from old.ask_id or new.replies_to_quote is distinct from old.replies_to_quote or new.replies_to_block is distinct from old.replies_to_block); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if tg_op = 'INSERT' or replacing then
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.author)->>'project';
    new.writer_person := case when (t.author)->>'kind' = 'user' then (t.author)->>'id' end;
    new.writer_recorded := false;
  end if;
end if;
t := new;
select * into writer from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (null::text)::text);
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := writer.writer_project;
  new.writer_project_known := writer.writer_project_known;
  new.recipient_project := writer.recipient_project;
end if;
if replacing then new.previous_project_key := old.project_key; new.previous_parties := old.parties; end if;
t := new;
if (tg_op = 'INSERT' or replacing) and (t.issue_key is not null) and not exists (select from public.issues p where p.key = t.issue_key) then
  raise exception 'the named parent of comments is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.issues p where p.key = t.issue_key for key share;
perform 1 from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null for key share;
perform 1 from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) for key share;
perform 1 from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) for key share;
perform 1 from public.asks p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select p.reader_person as person from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.reader_person is not null union all select p.reader_person as person from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.reader_person is not null union all select p.reader_person as person from public.asks p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id and p.reader_person is not null) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select p.project_key as project from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) union all select unnest(p.target_project_keys) as project from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) union all select p.project_key as project from public.asks p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id) copied where project is not null and project <> '' order by project);
  if not (not exists (select from public.comments p where ((t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where ((t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.asks p where ((t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id) and (p.project_key is null and p.owner is null))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.reader_person is not null union all select p.target_parties as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.reader_person is not null union all select p.parties as parties from public.asks p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id and p.reader_person is not null union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select p.parties as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.reader_person is not null union all select p.target_parties as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.reader_person is not null union all select p.parties as parties from public.asks p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id and p.reader_person is not null union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select p.parties as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.reader_person is not null union all select p.target_parties as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.reader_person is not null union all select p.parties as parties from public.asks p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id and p.reader_person is not null union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.comments p where ((t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where ((t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.asks p where ((t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id) and (p.project_key is null and p.owner is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select p.project_key as project from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) union all select unnest(p.target_project_keys) as project from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) union all select p.project_key as project from public.asks p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.reader_person is not null union all select p.target_parties as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.reader_person is not null union all select p.parties as parties from public.asks p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id and p.reader_person is not null) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.reader_person is not null union all select p.target_parties as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.reader_person is not null union all select p.parties as parties from public.asks p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id and p.reader_person is not null) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.reader_person is not null union all select p.target_parties as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.reader_person is not null union all select p.parties as parties from public.asks p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id and p.reader_person is not null) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person union all select person from (select p.reader_person as person from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.reader_person is not null union all select p.reader_person as person from public.comments p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to) and p.reader_person is not null union all select p.reader_person as person from public.asks p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id and p.reader_person is not null) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null union all select t.reader_person as person where t.reader_person is not null union all select coalesce(nullif(public.user_threads_login(p.made_by ->> 'owner'), ''), case when p.made_by ->> 'kind' = 'user' then public.user_threads_login(p.made_by ->> 'id') end, '') as person from public.graph_nodes p where p.kind = 'comment' and p.id = t.id::text and p.visibility = 'author') readers) as key_reader_person, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (case when p.project_key is null and null::text is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and null::text is null then 'unknown' else 'parent' end)::text as writer_origin from public.issues p where p.key = t.issue_key union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.subject_project is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.subject_project is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null union all select 2 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (null::text)::text) writer union all select 3 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.comments p where ((t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where ((t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = coalesce(t.answers, t.reply_to)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.asks p where ((t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.ask_id) and (p.project_key is null and p.owner is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person union all select t.reader_person as person where t.reader_person is not null union all select coalesce(nullif(public.user_threads_login(p.made_by ->> 'owner'), ''), case when p.made_by ->> 'kind' = 'user' then public.user_threads_login(p.made_by ->> 'id') end, '') as person from public.graph_nodes p where p.kind = 'comment' and p.id = t.id::text and p.visibility = 'author') readers) as key_reader_person, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (case when p.project_key is null and null::text is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and null::text is null then 'unknown' else 'parent' end)::text as writer_origin from public.issues p where p.key = t.issue_key union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.subject_project is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.subject_project is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null union all select 2 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 3 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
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
revoke all on function public.comments_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.comments for each row execute function public.comments_row_security_stamp();
alter table only "public"."comments" enable row level security;
create policy dispatch_row_security on "public"."comments" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."comments" using (not (select public.dispatch_request_role()));
alter table "public"."component_depends" add column if not exists "project_key" text;
alter table only "public"."component_depends" enable row level security;
create policy dispatch_row_security on "public"."component_depends" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."component_depends" using (not (select public.dispatch_request_role()));
alter table "public"."component_facts" add column if not exists "project_key" text;
alter table only "public"."component_facts" enable row level security;
create policy dispatch_row_security on "public"."component_facts" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."component_facts" using (not (select public.dispatch_request_role()));
alter table "public"."components" add column if not exists "project_key" text;
alter table only "public"."components" enable row level security;
create policy dispatch_row_security on "public"."components" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."components" using (not (select public.dispatch_request_role()));
alter table "public"."core_outage_effects" add column if not exists "project" text;
alter table only "public"."core_outage_effects" enable row level security;
create policy dispatch_row_security on "public"."core_outage_effects" to dispatch_app using (("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and ((select public.dispatch_viewer_open()))))) with check (("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."core_outage_effects" using (not (select public.dispatch_request_role()));
alter table "public"."core_outage_items" add column if not exists "project" text;
alter table only "public"."core_outage_items" enable row level security;
create policy dispatch_row_security on "public"."core_outage_items" to dispatch_app using (("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and ((select public.dispatch_viewer_open()))))) with check (("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."core_outage_items" using (not (select public.dispatch_request_role()));
alter table "public"."decision_keeps" add column if not exists "project_key" text;
alter table "public"."decision_keeps" add column if not exists "owner" text;
alter table "public"."decision_keeps" add column if not exists "parties" text[];
alter table "public"."decision_keeps" add column if not exists writer_project text, add column if not exists writer_person text, add column if not exists writer_recorded boolean, add column if not exists writer_decides boolean, add column if not exists writer_project_known boolean, add column if not exists writer_origin text, add column if not exists recipient_project text;
create or replace function public.decision_keeps_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.decision_keeps; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
if tg_op = 'INSERT' or replacing then
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (jsonb_build_object('kind', 'user', 'id', t.kept_by))->>'project';
    new.writer_person := case when (jsonb_build_object('kind', 'user', 'id', t.kept_by))->>'kind' = 'user' then (jsonb_build_object('kind', 'user', 'id', t.kept_by))->>'id' end;
    new.writer_recorded := false;
  end if;
end if;
t := new;
select * into writer from public.dispatch_writer_keys((jsonb_build_object('kind', 'user', 'id', t.kept_by))::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), ('person:' || t.kept_by)::text, (null::text)::text);
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := writer.writer_project;
  new.writer_project_known := writer.writer_project_known;
  new.recipient_project := writer.recipient_project;
end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.subject_project is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.subject_project is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from public.dispatch_writer_keys((jsonb_build_object('kind', 'user', 'id', t.kept_by))::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), ('person:' || t.kept_by)::text, (null::text)::text) writer union all select 2 as place, (null::text)::text as project, ('person:' || t.kept_by)::text as owner, (array(select distinct person from unnest(array[('person:' || t.kept_by)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.subject_project is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.subject_project is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (null::text)::text as project, ('person:' || t.kept_by)::text as owner, (array(select distinct person from unnest(array[('person:' || t.kept_by)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
return new;
end
$$;
revoke all on function public.decision_keeps_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.decision_keeps for each row execute function public.decision_keeps_row_security_stamp();
alter table only "public"."decision_keeps" enable row level security;
create policy dispatch_row_security on "public"."decision_keeps" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."decision_keeps" using (not (select public.dispatch_request_role()));
alter table "public"."definitions" add column if not exists "project" text;
alter table "public"."definitions" add column if not exists "owner" text;
alter table "public"."definitions" add column if not exists "parties" text[];
alter table "public"."definitions" add column if not exists "reader_person" text;
alter table "public"."definitions" add column if not exists writer_project text, add column if not exists writer_person text, add column if not exists writer_recorded boolean, add column if not exists writer_decides boolean, add column if not exists writer_project_known boolean, add column if not exists writer_origin text, add column if not exists recipient_project text;
alter table "public"."definitions" add column if not exists copied_reader_people text[];
create or replace function public.definitions_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.definitions; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project is null and old.owner is null; end if;
t := new;
if tg_op = 'INSERT' or replacing then
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (jsonb_build_object('kind', 'user', 'id', t.person))->>'project';
    new.writer_person := case when (jsonb_build_object('kind', 'user', 'id', t.person))->>'kind' = 'user' then (jsonb_build_object('kind', 'user', 'id', t.person))->>'id' end;
    new.writer_recorded := false;
  end if;
end if;
t := new;
select * into writer from public.dispatch_writer_keys((jsonb_build_object('kind', 'user', 'id', t.person))::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), ('person:' || t.person)::text, (null::text)::text);
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := writer.writer_project;
  new.writer_project_known := writer.writer_project_known;
  new.recipient_project := writer.recipient_project;
end if;
t := new;
perform 1 from public.asks p where p.id = t.ask_id for key share;
perform 1 from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null) readers) as key_reader_person, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.project_key is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.asks p where p.id = t.ask_id union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.subject_project is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.subject_project is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null union all select 2 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from public.dispatch_writer_keys((jsonb_build_object('kind', 'user', 'id', t.person))::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), ('person:' || t.person)::text, (null::text)::text) writer union all select 3 as place, (null::text)::text as project, ('person:' || t.person)::text as owner, (array(select distinct person from unnest(array[('person:' || t.person)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.project_key is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.asks p where p.id = t.ask_id union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.subject_project is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.subject_project is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null union all select 2 as place, (t.project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 3 as place, (null::text)::text as project, ('person:' || t.person)::text as owner, (array(select distinct person from unnest(array[('person:' || t.person)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project := k.key_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.reader_person := k.key_reader_person;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
return new;
end
$$;
revoke all on function public.definitions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.definitions for each row execute function public.definitions_row_security_stamp();
alter table only "public"."definitions" enable row level security;
create policy dispatch_row_security on "public"."definitions" to dispatch_app using ((("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[])))) with check ((("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))));
create policy dispatch_other_roles on "public"."definitions" using (not (select public.dispatch_request_role()));
alter table "public"."delivery_intents" add column if not exists "project_key" text;
alter table "public"."delivery_intents" add column if not exists "owner" text;
alter table "public"."delivery_intents" add column if not exists "parties" text[];
alter table "public"."delivery_intents" add column if not exists "target_project_keys" text[];
alter table "public"."delivery_intents" add column if not exists "target_owner_required" boolean;
alter table "public"."delivery_intents" add column if not exists "target_parties" text[];
alter table "public"."delivery_intents" add column if not exists "reader_person" text;
alter table "public"."delivery_intents" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."delivery_intents" add column if not exists copied_reader_people text[];
create or replace function public.delivery_intents_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.delivery_intents; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := (new.post_kind is distinct from old.post_kind or new.post_id is distinct from old.post_id); copy_replacing := (new.post_kind is distinct from old.post_kind or new.post_id is distinct from old.post_id); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.comments p where t.post_kind = 'comment' and p.id = t.post_id for key share;
perform 1 from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id for key share;
perform 1 from public.comments p where t.post_kind = 'comment' and p.id = t.post_id for key share;
perform 1 from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select p.reader_person as person from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(p.target_project_keys) as project from public.comments p where t.post_kind = 'comment' and p.id = t.post_id union all select unnest(p.target_project_keys) as project from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id) copied where project is not null and project <> '' order by project);
  if not (not exists (select from public.comments p where (t.post_kind = 'comment' and p.id = t.post_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.post_kind in ('message', 'broadcast') and p.id = t.post_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (t.post_kind = 'comment' and p.id = t.post_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.post_kind in ('message', 'broadcast') and p.id = t.post_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select p.target_parties as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.comments p where (t.post_kind = 'comment' and p.id = t.post_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.post_kind in ('message', 'broadcast') and p.id = t.post_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (t.post_kind = 'comment' and p.id = t.post_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.post_kind in ('message', 'broadcast') and p.id = t.post_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(p.target_project_keys) as project from public.comments p where t.post_kind = 'comment' and p.id = t.post_id union all select unnest(p.target_project_keys) as project from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person union all select person from (select p.reader_person as person from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id union all select 1 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.comments p where (t.post_kind = 'comment' and p.id = t.post_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.post_kind in ('message', 'broadcast') and p.id = t.post_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (t.post_kind = 'comment' and p.id = t.post_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.post_kind in ('message', 'broadcast') and p.id = t.post_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties ) homes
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
revoke all on function public.delivery_intents_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.delivery_intents for each row execute function public.delivery_intents_row_security_stamp();
alter table only "public"."delivery_intents" enable row level security;
create policy dispatch_row_security on "public"."delivery_intents" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."delivery_intents" using (not (select public.dispatch_request_role()));
alter table "public"."design_gate_changes" add column if not exists "project_key" text;
create or replace function public.design_gate_changes_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.design_gate_changes; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
perform 1 from public.issues p where p.key = t.issue for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.design_gate_changes_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.design_gate_changes for each row execute function public.design_gate_changes_row_security_stamp();
alter table only "public"."design_gate_changes" enable row level security;
create policy dispatch_row_security on "public"."design_gate_changes" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."design_gate_changes" using (not (select public.dispatch_request_role()));
alter table "public"."design_gate_publications" add column if not exists "project_key" text;
create or replace function public.design_gate_publications_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.design_gate_publications; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
perform 1 from public.issues p where p.key = t.issue for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.design_gate_publications_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.design_gate_publications for each row execute function public.design_gate_publications_row_security_stamp();
alter table only "public"."design_gate_publications" enable row level security;
create policy dispatch_row_security on "public"."design_gate_publications" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."design_gate_publications" using (not (select public.dispatch_request_role()));
alter table "public"."design_gates" add column if not exists "project_key" text;
create or replace function public.design_gates_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.design_gates; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
perform 1 from public.issues p where p.key = t.issue for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.design_gates_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.design_gates for each row execute function public.design_gates_row_security_stamp();
alter table only "public"."design_gates" enable row level security;
create policy dispatch_row_security on "public"."design_gates" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."design_gates" using (not (select public.dispatch_request_role()));
alter table "public"."doc_ask_block_authors" add column if not exists "project_key" text;
alter table "public"."doc_ask_block_authors" add column if not exists "owner" text;
alter table "public"."doc_ask_block_authors" add column if not exists "parties" text[];
create or replace function public.doc_ask_block_authors_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.doc_ask_block_authors; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.doc_ask_block_authors_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.doc_ask_block_authors for each row execute function public.doc_ask_block_authors_row_security_stamp();
alter table only "public"."doc_ask_block_authors" enable row level security;
create policy dispatch_row_security on "public"."doc_ask_block_authors" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."doc_ask_block_authors" using (not (select public.dispatch_request_role()));
alter table "public"."doc_checkpoints" add column if not exists "project_key" text;
alter table "public"."doc_checkpoints" add column if not exists "owner" text;
alter table "public"."doc_checkpoints" add column if not exists "parties" text[];
create or replace function public.doc_checkpoints_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.doc_checkpoints; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.doc_checkpoints_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.doc_checkpoints for each row execute function public.doc_checkpoints_row_security_stamp();
alter table only "public"."doc_checkpoints" enable row level security;
create policy dispatch_row_security on "public"."doc_checkpoints" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."doc_checkpoints" using (not (select public.dispatch_request_role()));
alter table "public"."doc_closed_edit_sources" add column if not exists "project_key" text;
alter table "public"."doc_closed_edit_sources" add column if not exists "owner" text;
alter table "public"."doc_closed_edit_sources" add column if not exists "parties" text[];
create or replace function public.doc_closed_edit_sources_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.doc_closed_edit_sources; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.doc_closed_edit_sources_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.doc_closed_edit_sources for each row execute function public.doc_closed_edit_sources_row_security_stamp();
alter table only "public"."doc_closed_edit_sources" enable row level security;
create policy dispatch_row_security on "public"."doc_closed_edit_sources" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."doc_closed_edit_sources" using (not (select public.dispatch_request_role()));
alter table only "public"."doc_compaction_owed" enable row level security;
create policy dispatch_row_security on "public"."doc_compaction_owed" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."doc_compaction_owed" using (not (select public.dispatch_request_role()));
alter table "public"."doc_conditional_edit_queue" add column if not exists "project_key" text;
alter table "public"."doc_conditional_edit_queue" add column if not exists "owner" text;
alter table "public"."doc_conditional_edit_queue" add column if not exists "parties" text[];
create or replace function public.doc_conditional_edit_queue_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.doc_conditional_edit_queue; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.doc_conditional_edit_queue_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.doc_conditional_edit_queue for each row execute function public.doc_conditional_edit_queue_row_security_stamp();
alter table only "public"."doc_conditional_edit_queue" enable row level security;
create policy dispatch_row_security on "public"."doc_conditional_edit_queue" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."doc_conditional_edit_queue" using (not (select public.dispatch_request_role()));
alter table "public"."doc_guarded_ranges" add column if not exists "project_key" text;
alter table "public"."doc_guarded_ranges" add column if not exists "owner" text;
alter table "public"."doc_guarded_ranges" add column if not exists "parties" text[];
create or replace function public.doc_guarded_ranges_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.doc_guarded_ranges; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.doc_guarded_ranges_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.doc_guarded_ranges for each row execute function public.doc_guarded_ranges_row_security_stamp();
alter table only "public"."doc_guarded_ranges" enable row level security;
create policy dispatch_row_security on "public"."doc_guarded_ranges" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."doc_guarded_ranges" using (not (select public.dispatch_request_role()));
alter table "public"."doc_pending_authors" add column if not exists "project_key" text;
alter table "public"."doc_pending_authors" add column if not exists "owner" text;
alter table "public"."doc_pending_authors" add column if not exists "parties" text[];
create or replace function public.doc_pending_authors_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.doc_pending_authors; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.doc_pending_authors_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.doc_pending_authors for each row execute function public.doc_pending_authors_row_security_stamp();
alter table only "public"."doc_pending_authors" enable row level security;
create policy dispatch_row_security on "public"."doc_pending_authors" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."doc_pending_authors" using (not (select public.dispatch_request_role()));
alter table "public"."doc_refused_clients" add column if not exists "project_key" text;
alter table "public"."doc_refused_clients" add column if not exists "owner" text;
alter table "public"."doc_refused_clients" add column if not exists "parties" text[];
create or replace function public.doc_refused_clients_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.doc_refused_clients; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.doc_refused_clients_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.doc_refused_clients for each row execute function public.doc_refused_clients_row_security_stamp();
alter table only "public"."doc_refused_clients" enable row level security;
create policy dispatch_row_security on "public"."doc_refused_clients" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."doc_refused_clients" using (not (select public.dispatch_request_role()));
alter table "public"."doc_retired_clients" add column if not exists "project_key" text;
alter table "public"."doc_retired_clients" add column if not exists "owner" text;
alter table "public"."doc_retired_clients" add column if not exists "parties" text[];
create or replace function public.doc_retired_clients_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.doc_retired_clients; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.doc_retired_clients_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.doc_retired_clients for each row execute function public.doc_retired_clients_row_security_stamp();
alter table only "public"."doc_retired_clients" enable row level security;
create policy dispatch_row_security on "public"."doc_retired_clients" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."doc_retired_clients" using (not (select public.dispatch_request_role()));
alter table only "public"."doc_settlements_pending" enable row level security;
create policy dispatch_row_security on "public"."doc_settlements_pending" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."doc_settlements_pending" using (not (select public.dispatch_request_role()));
alter table "public"."doc_snapshots" add column if not exists "project_key" text;
alter table "public"."doc_snapshots" add column if not exists "owner" text;
alter table "public"."doc_snapshots" add column if not exists "parties" text[];
create or replace function public.doc_snapshots_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.doc_snapshots; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.doc_snapshots_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.doc_snapshots for each row execute function public.doc_snapshots_row_security_stamp();
alter table only "public"."doc_snapshots" enable row level security;
create policy dispatch_row_security on "public"."doc_snapshots" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."doc_snapshots" using (not (select public.dispatch_request_role()));
alter table "public"."doc_updates" add column if not exists "project_key" text;
alter table "public"."doc_updates" add column if not exists "owner" text;
alter table "public"."doc_updates" add column if not exists "parties" text[];
create or replace function public.doc_updates_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.doc_updates; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.doc_updates_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.doc_updates for each row execute function public.doc_updates_row_security_stamp();
alter table only "public"."doc_updates" enable row level security;
create policy dispatch_row_security on "public"."doc_updates" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."doc_updates" using (not (select public.dispatch_request_role()));
alter table "public"."document_block_texts" add column if not exists "project_key" text;
alter table "public"."document_block_texts" add column if not exists "owner" text;
alter table "public"."document_block_texts" add column if not exists "parties" text[];
create or replace function public.document_block_texts_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.document_block_texts; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifact_versions p where p.artifact_id = t.artifact_id and p.number = t.version for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifact_versions p where p.artifact_id = t.artifact_id and p.number = t.version) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.document_block_texts_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.document_block_texts for each row execute function public.document_block_texts_row_security_stamp();
alter table only "public"."document_block_texts" enable row level security;
create policy dispatch_row_security on "public"."document_block_texts" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."document_block_texts" using (not (select public.dispatch_request_role()));
alter table "public"."document_block_versions" add column if not exists "project_key" text;
alter table "public"."document_block_versions" add column if not exists "owner" text;
alter table "public"."document_block_versions" add column if not exists "parties" text[];
create or replace function public.document_block_versions_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.document_block_versions; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.document_block_versions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.document_block_versions for each row execute function public.document_block_versions_row_security_stamp();
alter table only "public"."document_block_versions" enable row level security;
create policy dispatch_row_security on "public"."document_block_versions" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."document_block_versions" using (not (select public.dispatch_request_role()));
alter table "public"."document_blocks" add column if not exists "project_key" text;
alter table "public"."document_blocks" add column if not exists "owner" text;
alter table "public"."document_blocks" add column if not exists "parties" text[];
create or replace function public.document_blocks_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.document_blocks; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.document_blocks_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.document_blocks for each row execute function public.document_blocks_row_security_stamp();
alter table only "public"."document_blocks" enable row level security;
create policy dispatch_row_security on "public"."document_blocks" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."document_blocks" using (not (select public.dispatch_request_role()));
alter table "public"."document_edit_notices" add column if not exists "project_key" text;
alter table "public"."document_edit_notices" add column if not exists "owner" text;
alter table "public"."document_edit_notices" add column if not exists "parties" text[];
create or replace function public.document_edit_notices_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.document_edit_notices; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.document_edit_notices_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.document_edit_notices for each row execute function public.document_edit_notices_row_security_stamp();
alter table only "public"."document_edit_notices" enable row level security;
create policy dispatch_row_security on "public"."document_edit_notices" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."document_edit_notices" using (not (select public.dispatch_request_role()));
alter table "public"."document_indexed_versions" add column if not exists "project_key" text;
alter table "public"."document_indexed_versions" add column if not exists "owner" text;
alter table "public"."document_indexed_versions" add column if not exists "parties" text[];
create or replace function public.document_indexed_versions_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.document_indexed_versions; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifact_versions p where p.artifact_id = t.artifact_id and p.number = t.version for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifact_versions p where p.artifact_id = t.artifact_id and p.number = t.version) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.document_indexed_versions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.document_indexed_versions for each row execute function public.document_indexed_versions_row_security_stamp();
alter table only "public"."document_indexed_versions" enable row level security;
create policy dispatch_row_security on "public"."document_indexed_versions" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."document_indexed_versions" using (not (select public.dispatch_request_role()));
alter table "public"."document_search" add column if not exists "project_key" text;
alter table "public"."document_search" add column if not exists "owner" text;
alter table "public"."document_search" add column if not exists "parties" text[];
create or replace function public.document_search_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.document_search; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.document_search_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.document_search for each row execute function public.document_search_row_security_stamp();
alter table only "public"."document_search" enable row level security;
create policy dispatch_row_security on "public"."document_search" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."document_search" using (not (select public.dispatch_request_role()));
alter table only "public"."document_search_backfill" enable row level security;
create policy dispatch_row_security on "public"."document_search_backfill" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."document_search_backfill" using (not (select public.dispatch_request_role()));
alter table "public"."embedding_issue_sources" add column if not exists "project_key" text;
create or replace function public.embedding_issue_sources_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.embedding_issue_sources; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
perform 1 from public.issues p where p.key = t.key for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.embedding_issue_sources_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.embedding_issue_sources for each row execute function public.embedding_issue_sources_row_security_stamp();
alter table only "public"."embedding_issue_sources" enable row level security;
create policy dispatch_row_security on "public"."embedding_issue_sources" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."embedding_issue_sources" using (not (select public.dispatch_request_role()));
alter table "public"."embedding_window_states" add column if not exists "project_key" text;
alter table "public"."embedding_window_states" add column if not exists "owner" text;
alter table "public"."embedding_window_states" add column if not exists "parties" text[];
alter table "public"."embedding_window_states" add column if not exists "target_project_keys" text[];
alter table "public"."embedding_window_states" add column if not exists "target_owner_required" boolean;
alter table "public"."embedding_window_states" add column if not exists "target_parties" text[];
alter table "public"."embedding_window_states" add column if not exists "reader_person" text;
alter table "public"."embedding_window_states" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."embedding_window_states" add column if not exists copied_reader_people text[];
create or replace function public.embedding_window_states_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.embedding_window_states; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.issues p where t.kind = 'issue' and p.key = t.owner_key for key share;
perform 1 from public.artifacts p where t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1) for key share;
perform 1 from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) for key share;
perform 1 from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) for key share;
perform 1 from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) for key share;
perform 1 from public.issues p where t.kind = 'issue' and p.key = t.owner_key for key share;
perform 1 from public.artifacts p where t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1) for key share;
perform 1 from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) for key share;
perform 1 from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) for key share;
perform 1 from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.issues p where (t.kind = 'issue' and p.key = t.owner_key) and (p.project_key is null)) and not exists (select from public.artifacts p where (t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1)) and (p.subject_project is null and p.owner is null)) and not exists (select from public.comments p where (t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.asks p where (t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) and (p.project_key is null and p.owner is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) union all select unnest(p.target_project_keys) as project from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where t.kind = 'issue' and p.key = t.owner_key union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1) union all select 2 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) union all select 3 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) union all select 4 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) union all select 5 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.issues p where (t.kind = 'issue' and p.key = t.owner_key) and (p.project_key is null)) and not exists (select from public.artifacts p where (t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1)) and (p.subject_project is null and p.owner is null)) and not exists (select from public.comments p where (t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.asks p where (t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) and (p.project_key is null and p.owner is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) union all select unnest(p.target_project_keys) as project from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where t.kind = 'issue' and p.key = t.owner_key union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1) union all select 2 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) union all select 3 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) union all select 4 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) union all select 5 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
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
revoke all on function public.embedding_window_states_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.embedding_window_states for each row execute function public.embedding_window_states_row_security_stamp();
alter table only "public"."embedding_window_states" enable row level security;
create policy dispatch_row_security on "public"."embedding_window_states" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."embedding_window_states" using (not (select public.dispatch_request_role()));
alter table "public"."embeddings" add column if not exists "project_key" text;
alter table "public"."embeddings" add column if not exists "owner" text;
alter table "public"."embeddings" add column if not exists "parties" text[];
alter table "public"."embeddings" add column if not exists "target_project_keys" text[];
alter table "public"."embeddings" add column if not exists "target_owner_required" boolean;
alter table "public"."embeddings" add column if not exists "target_parties" text[];
alter table "public"."embeddings" add column if not exists "reader_person" text;
alter table "public"."embeddings" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."embeddings" add column if not exists copied_reader_people text[];
create or replace function public.embeddings_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.embeddings; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.issues p where t.kind = 'issue' and p.key = t.id for key share;
perform 1 from public.artifacts p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1) for key share;
perform 1 from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) for key share;
perform 1 from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) for key share;
perform 1 from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) for key share;
perform 1 from public.issues p where t.kind = 'issue' and p.key = t.id for key share;
perform 1 from public.artifacts p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1) for key share;
perform 1 from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) for key share;
perform 1 from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) for key share;
perform 1 from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.issues p where (t.kind = 'issue' and p.key = t.id) and (p.project_key is null)) and not exists (select from public.artifacts p where (t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1)) and (p.subject_project is null and p.owner is null)) and not exists (select from public.comments p where (t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.asks p where (t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) and (p.project_key is null and p.owner is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) union all select unnest(p.target_project_keys) as project from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where t.kind = 'issue' and p.key = t.id union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1) union all select 2 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) union all select 3 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) union all select 4 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) union all select 5 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.issues p where (t.kind = 'issue' and p.key = t.id) and (p.project_key is null)) and not exists (select from public.artifacts p where (t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1)) and (p.subject_project is null and p.owner is null)) and not exists (select from public.comments p where (t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.asks p where (t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) and (p.project_key is null and p.owner is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) union all select unnest(p.target_project_keys) as project from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where t.kind = 'issue' and p.key = t.id union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1) union all select 2 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) union all select 3 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) union all select 4 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) union all select 5 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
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
revoke all on function public.embeddings_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.embeddings for each row execute function public.embeddings_row_security_stamp();
alter table only "public"."embeddings" enable row level security;
create policy dispatch_row_security on "public"."embeddings" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."embeddings" using (not (select public.dispatch_request_role()));
alter table only "public"."embeddings_project_key_backfill" enable row level security;
create policy dispatch_row_security on "public"."embeddings_project_key_backfill" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."embeddings_project_key_backfill" using (not (select public.dispatch_request_role()));
alter table "public"."event_write_ids" add column if not exists "project_key" text;
create or replace function public.event_write_ids_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.event_write_ids; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
perform 1 from public.issues p where p.key = t.issue_key for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.event_write_ids_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.event_write_ids for each row execute function public.event_write_ids_row_security_stamp();
alter table only "public"."event_write_ids" enable row level security;
create policy dispatch_row_security on "public"."event_write_ids" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."event_write_ids" using (not (select public.dispatch_request_role()));
alter table "public"."events" add column if not exists "subject_project" text;
alter table "public"."events" add column if not exists "owner" text;
alter table "public"."events" add column if not exists "parties" text[];
alter table "public"."events" add column if not exists "target_project_keys" text[];
alter table "public"."events" add column if not exists "target_owner_required" boolean;
alter table "public"."events" add column if not exists "target_parties" text[];
alter table "public"."events" add column if not exists "reader_person" text;
alter table "public"."events" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."events" add column if not exists writer_project text, add column if not exists writer_person text, add column if not exists writer_recorded boolean, add column if not exists writer_decides boolean, add column if not exists writer_project_known boolean, add column if not exists writer_origin text, add column if not exists recipient_project text;
alter table "public"."events" add column if not exists copied_reader_people text[];
create or replace function public.events_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.events; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := (new.actor is distinct from old.actor or new.payload is distinct from old.payload or new.type is distinct from old.type or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id or new.project_key is distinct from old.project_key); copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null; end if;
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
select * into writer from public.dispatch_writer_keys((t.actor)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text, (null::text)::text);
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := writer.writer_project;
  new.writer_project_known := writer.writer_project_known;
  new.recipient_project := writer.recipient_project;
end if;
t := new;
perform 1 from public.asks p where t.type like 'ask.%' and p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id') for key share;
perform 1 from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') for key share;
perform 1 from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') for key share;
perform 1 from public.issues p where t.type in ('child.added', 'child.status', 'child.removed') and p.key = t.payload ->> 'child_key' for key share;
perform 1 from public.projects p where p.key = t.project_key for key share;
perform 1 from public.issues p where p.key = t.issue_key for key share;
perform 1 from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null for key share;
perform 1 from public.artifact_versions p where t.type = 'references.published' and p.artifact_id::text = t.payload ->> 'artifact_id' and p.number::text = t.payload ->> 'version' for key share;
perform 1 from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') for key share;
perform 1 from public.comments p where t.type like 'comment.%' and p.id::text = t.payload ->> 'id' for key share;
perform 1 from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') for key share;
perform 1 from public.asks p where t.type = 'ask.edited' and p.id::text = t.payload ->> 'id' for key share;
perform 1 from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') for key share;
perform 1 from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') for key share;
perform 1 from public.message_deliveries p where t.type = 'message.delivery' and p.message_id::text = t.payload ->> 'message_id' and p.attempt::text = t.payload ->> 'attempt' for key share;
perform 1 from public.comment_deliveries p where t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target' for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select p.reader_person as person from public.asks p where t.type like 'ask.%' and p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id') and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.type like 'comment.%' and p.id::text = t.payload ->> 'id' and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') and p.reader_person is not null union all select p.reader_person as person from public.comment_deliveries p where t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target' and p.reader_person is not null) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(p.target_project_keys) as project from public.comments p where t.type like 'comment.%' and p.id::text = t.payload ->> 'id' union all select unnest(p.target_project_keys) as project from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') union all select p.previous_project_key as project from public.asks p where t.type = 'ask.edited' and p.id::text = t.payload ->> 'id' union all select unnest(p.target_project_keys) as project from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') union all select unnest(p.target_project_keys) as project from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') union all select unnest(p.target_project_keys) as project from public.message_deliveries p where t.type = 'message.delivery' and p.message_id::text = t.payload ->> 'message_id' and p.attempt::text = t.payload ->> 'attempt' union all select unnest(p.target_project_keys) as project from public.comment_deliveries p where t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target') copied where project is not null and project <> '' order by project);
  if not (not exists (select from public.asks p where (t.type like 'ask.%' and p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) and (p.project_key is null and p.owner is null)) and not exists (select from public.comments p where (t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.issues p where (t.type in ('child.added', 'child.status', 'child.removed') and p.key = t.payload ->> 'child_key') and (p.project_key is null)) and not exists (select from public.projects p where (p.key = t.project_key) and (p.key is null)) and not exists (select from public.issues p where (p.key = t.issue_key) and (p.project_key is null)) and not exists (select from public.artifacts p where (p.id = t.artifact_id and p.session_id is null and p.project_key is not null) and (p.subject_project is null and p.owner is null)) and not exists (select from public.artifact_versions p where (t.type = 'references.published' and p.artifact_id::text = t.payload ->> 'artifact_id' and p.number::text = t.payload ->> 'version') and (p.project_key is null and p.owner is null)) and not exists (select from public.messages p where (t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (t.type like 'comment.%' and p.id::text = t.payload ->> 'id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.message_deliveries p where (t.type = 'message.delivery' and p.message_id::text = t.payload ->> 'message_id' and p.attempt::text = t.payload ->> 'attempt') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comment_deliveries p where (t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where t.type like 'comment.%' and p.id::text = t.payload ->> 'id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.type like 'comment.%' and p.id::text = t.payload ->> 'id' and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') and p.target_owner_required union all select p.previous_parties as parties from public.asks p where t.type = 'ask.edited' and p.id::text = t.payload ->> 'id' and p.previous_project_key is null and p.previous_parties is not null union all select p.target_parties as parties from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') and p.target_owner_required union all select p.target_parties as parties from public.message_deliveries p where t.type = 'message.delivery' and p.message_id::text = t.payload ->> 'message_id' and p.attempt::text = t.payload ->> 'attempt' and p.target_owner_required union all select p.target_parties as parties from public.comment_deliveries p where t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comment_deliveries p where t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target' and p.reader_person is not null union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where t.type like 'comment.%' and p.id::text = t.payload ->> 'id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.type like 'comment.%' and p.id::text = t.payload ->> 'id' and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') and p.target_owner_required union all select p.previous_parties as parties from public.asks p where t.type = 'ask.edited' and p.id::text = t.payload ->> 'id' and p.previous_project_key is null and p.previous_parties is not null union all select p.target_parties as parties from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') and p.target_owner_required union all select p.target_parties as parties from public.message_deliveries p where t.type = 'message.delivery' and p.message_id::text = t.payload ->> 'message_id' and p.attempt::text = t.payload ->> 'attempt' and p.target_owner_required union all select p.target_parties as parties from public.comment_deliveries p where t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comment_deliveries p where t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target' and p.reader_person is not null union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select p.target_parties as parties from public.comments p where t.type like 'comment.%' and p.id::text = t.payload ->> 'id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.type like 'comment.%' and p.id::text = t.payload ->> 'id' and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') and p.target_owner_required union all select p.previous_parties as parties from public.asks p where t.type = 'ask.edited' and p.id::text = t.payload ->> 'id' and p.previous_project_key is null and p.previous_parties is not null union all select p.target_parties as parties from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') and p.target_owner_required union all select p.target_parties as parties from public.message_deliveries p where t.type = 'message.delivery' and p.message_id::text = t.payload ->> 'message_id' and p.attempt::text = t.payload ->> 'attempt' and p.target_owner_required union all select p.target_parties as parties from public.comment_deliveries p where t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comment_deliveries p where t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target' and p.reader_person is not null union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.asks p where (t.type like 'ask.%' and p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) and (p.project_key is null and p.owner is null)) and not exists (select from public.comments p where (t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.issues p where (t.type in ('child.added', 'child.status', 'child.removed') and p.key = t.payload ->> 'child_key') and (p.project_key is null)) and not exists (select from public.projects p where (p.key = t.project_key) and (p.key is null)) and not exists (select from public.issues p where (p.key = t.issue_key) and (p.project_key is null)) and not exists (select from public.artifacts p where (p.id = t.artifact_id and p.session_id is null and p.project_key is not null) and (p.subject_project is null and p.owner is null)) and not exists (select from public.artifact_versions p where (t.type = 'references.published' and p.artifact_id::text = t.payload ->> 'artifact_id' and p.number::text = t.payload ->> 'version') and (p.project_key is null and p.owner is null)) and not exists (select from public.messages p where (t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (t.type like 'comment.%' and p.id::text = t.payload ->> 'id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.message_deliveries p where (t.type = 'message.delivery' and p.message_id::text = t.payload ->> 'message_id' and p.attempt::text = t.payload ->> 'attempt') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comment_deliveries p where (t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(p.target_project_keys) as project from public.comments p where t.type like 'comment.%' and p.id::text = t.payload ->> 'id' union all select unnest(p.target_project_keys) as project from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') union all select p.previous_project_key as project from public.asks p where t.type = 'ask.edited' and p.id::text = t.payload ->> 'id' union all select unnest(p.target_project_keys) as project from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') union all select unnest(p.target_project_keys) as project from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') union all select unnest(p.target_project_keys) as project from public.message_deliveries p where t.type = 'message.delivery' and p.message_id::text = t.payload ->> 'message_id' and p.attempt::text = t.payload ->> 'attempt' union all select unnest(p.target_project_keys) as project from public.comment_deliveries p where t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target') source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.comments p where t.type like 'comment.%' and p.id::text = t.payload ->> 'id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.type like 'comment.%' and p.id::text = t.payload ->> 'id' and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') and p.target_owner_required union all select p.previous_parties as parties from public.asks p where t.type = 'ask.edited' and p.id::text = t.payload ->> 'id' and p.previous_project_key is null and p.previous_parties is not null union all select p.target_parties as parties from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') and p.target_owner_required union all select p.target_parties as parties from public.message_deliveries p where t.type = 'message.delivery' and p.message_id::text = t.payload ->> 'message_id' and p.attempt::text = t.payload ->> 'attempt' and p.target_owner_required union all select p.target_parties as parties from public.comment_deliveries p where t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comment_deliveries p where t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target' and p.reader_person is not null) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.comments p where t.type like 'comment.%' and p.id::text = t.payload ->> 'id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.type like 'comment.%' and p.id::text = t.payload ->> 'id' and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') and p.target_owner_required union all select p.previous_parties as parties from public.asks p where t.type = 'ask.edited' and p.id::text = t.payload ->> 'id' and p.previous_project_key is null and p.previous_parties is not null union all select p.target_parties as parties from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') and p.target_owner_required union all select p.target_parties as parties from public.message_deliveries p where t.type = 'message.delivery' and p.message_id::text = t.payload ->> 'message_id' and p.attempt::text = t.payload ->> 'attempt' and p.target_owner_required union all select p.target_parties as parties from public.comment_deliveries p where t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comment_deliveries p where t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target' and p.reader_person is not null) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.comments p where t.type like 'comment.%' and p.id::text = t.payload ->> 'id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.type like 'comment.%' and p.id::text = t.payload ->> 'id' and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') and p.target_owner_required union all select p.previous_parties as parties from public.asks p where t.type = 'ask.edited' and p.id::text = t.payload ->> 'id' and p.previous_project_key is null and p.previous_parties is not null union all select p.target_parties as parties from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') and p.target_owner_required union all select p.target_parties as parties from public.message_deliveries p where t.type = 'message.delivery' and p.message_id::text = t.payload ->> 'message_id' and p.attempt::text = t.payload ->> 'attempt' and p.target_owner_required union all select p.target_parties as parties from public.comment_deliveries p where t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comment_deliveries p where t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target' and p.reader_person is not null) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person union all select person from (select p.reader_person as person from public.asks p where t.type like 'ask.%' and p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id') and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.type like 'comment.%' and p.id::text = t.payload ->> 'id' and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') and p.reader_person is not null union all select p.reader_person as person from public.comment_deliveries p where t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target' and p.reader_person is not null) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.project_key is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.asks p where t.type like 'ask.%' and p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id') union all select 1 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.project_key is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.comments p where t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id') union all select 2 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.project_key is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') union all select 3 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (case when p.project_key is null and null::text is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and null::text is null then 'unknown' else 'parent' end)::text as writer_origin from public.issues p where t.type in ('child.added', 'child.status', 'child.removed') and p.key = t.payload ->> 'child_key' union all select 4 as place, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (case when p.key is null and null::text is null then null::boolean else false end)::boolean as writer_decides, (case when p.key is null and null::text is null then 'unknown' else 'parent' end)::text as writer_origin from public.projects p where p.key = t.project_key union all select 5 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (case when p.project_key is null and null::text is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and null::text is null then 'unknown' else 'parent' end)::text as writer_origin from public.issues p where p.key = t.issue_key union all select 6 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.subject_project is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.subject_project is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null union all select 7 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.project_key is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifact_versions p where t.type = 'references.published' and p.artifact_id::text = t.payload ->> 'artifact_id' and p.number::text = t.payload ->> 'version' union all select 8 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.project_key is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.messages p where t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id') union all select 9 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from public.dispatch_writer_keys((t.actor)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text, (null::text)::text) writer union all select 10 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.asks p where (t.type like 'ask.%' and p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) and (p.project_key is null and p.owner is null)) and not exists (select from public.comments p where (t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.issues p where (t.type in ('child.added', 'child.status', 'child.removed') and p.key = t.payload ->> 'child_key') and (p.project_key is null)) and not exists (select from public.projects p where (p.key = t.project_key) and (p.key is null)) and not exists (select from public.issues p where (p.key = t.issue_key) and (p.project_key is null)) and not exists (select from public.artifacts p where (p.id = t.artifact_id and p.session_id is null and p.project_key is not null) and (p.subject_project is null and p.owner is null)) and not exists (select from public.artifact_versions p where (t.type = 'references.published' and p.artifact_id::text = t.payload ->> 'artifact_id' and p.number::text = t.payload ->> 'version') and (p.project_key is null and p.owner is null)) and not exists (select from public.messages p where (t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (t.type like 'comment.%' and p.id::text = t.payload ->> 'id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.message_deliveries p where (t.type = 'message.delivery' and p.message_id::text = t.payload ->> 'message_id' and p.attempt::text = t.payload ->> 'attempt') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comment_deliveries p where (t.type = 'comment.delivery' and p.comment_id::text = t.payload ->> 'comment_id' and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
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
create or replace trigger zz_row_security_stamp before insert or update on public.events for each row execute function public.events_row_security_stamp();
alter table only "public"."events" enable row level security;
create policy dispatch_row_security on "public"."events" to dispatch_app using ((("subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("subject_project" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("subject_project" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."events" using (not (select public.dispatch_request_role()));
alter table "public"."file_text" add column if not exists "project_key" text;
alter table "public"."file_text" add column if not exists "owner" text;
alter table "public"."file_text" add column if not exists "parties" text[];
create or replace function public.file_text_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.file_text; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.file_text_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.file_text for each row execute function public.file_text_row_security_stamp();
alter table only "public"."file_text" enable row level security;
create policy dispatch_row_security on "public"."file_text" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."file_text" using (not (select public.dispatch_request_role()));
alter table "public"."going_events" add column if not exists "project_key" text;
alter table "public"."going_events" add column if not exists "owner" text;
alter table "public"."going_events" add column if not exists "parties" text[];
alter table "public"."going_events" add column if not exists "target_project_keys" text[];
alter table "public"."going_events" add column if not exists "target_owner_required" boolean;
alter table "public"."going_events" add column if not exists "target_parties" text[];
alter table "public"."going_events" add column if not exists "reader_person" text;
alter table "public"."going_events" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."going_events" add column if not exists copied_reader_people text[];
create or replace function public.going_events_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.going_events; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing) and (true) and not exists (select from public.going_requests p where p.id = t.request_id) then
  raise exception 'the named parent of going_events is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.going_requests p where p.id = t.request_id for key share;
perform 1 from public.going_requests p where p.id = t.request_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.going_requests p where (p.id = t.request_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.going_requests p where p.id = t.request_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.going_requests p where p.id = t.request_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_requests p where p.id = t.request_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.going_requests p where p.id = t.request_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_requests p where p.id = t.request_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.going_requests p where p.id = t.request_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_requests p where p.id = t.request_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.going_requests p where p.id = t.request_id and p.reader_person is not null union all select p.reader_person as person from public.going_requests p where p.id = t.request_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.going_requests p where p.id = t.request_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.going_requests p where (p.id = t.request_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.going_requests p where p.id = t.request_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.going_requests p where p.id = t.request_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_requests p where p.id = t.request_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.going_requests p where p.id = t.request_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_requests p where p.id = t.request_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.going_requests p where p.id = t.request_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_requests p where p.id = t.request_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.going_requests p where p.id = t.request_id and p.reader_person is not null union all select p.reader_person as person from public.going_requests p where p.id = t.request_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.going_requests p where p.id = t.request_id) homes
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
revoke all on function public.going_events_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.going_events for each row execute function public.going_events_row_security_stamp();
alter table only "public"."going_events" enable row level security;
create policy dispatch_row_security on "public"."going_events" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."going_events" using (not (select public.dispatch_request_role()));
alter table "public"."going_plan_rows" add column if not exists "project_key" text;
alter table "public"."going_plan_rows" add column if not exists "owner" text;
alter table "public"."going_plan_rows" add column if not exists "parties" text[];
alter table "public"."going_plan_rows" add column if not exists "target_project_keys" text[];
alter table "public"."going_plan_rows" add column if not exists "target_owner_required" boolean;
alter table "public"."going_plan_rows" add column if not exists "target_parties" text[];
alter table "public"."going_plan_rows" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
create or replace function public.going_plan_rows_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.going_plan_rows; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing) and (true) and not exists (select from public.going_plans p where p.run_id = t.run_id and p.plan = t.plan) then
  raise exception 'the named parent of going_plan_rows is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.going_plans p where p.run_id = t.run_id and p.plan = t.plan for key share;
perform 1 from public.going_plans p where p.run_id = t.run_id and p.plan = t.plan for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.going_plans p where (p.run_id = t.run_id and p.plan = t.plan) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.going_plans p where p.run_id = t.run_id and p.plan = t.plan union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.going_plans p where p.run_id = t.run_id and p.plan = t.plan and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.going_plans p where p.run_id = t.run_id and p.plan = t.plan and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.going_plans p where p.run_id = t.run_id and p.plan = t.plan and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.going_plans p where p.run_id = t.run_id and p.plan = t.plan) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.going_plans p where (p.run_id = t.run_id and p.plan = t.plan) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.going_plans p where p.run_id = t.run_id and p.plan = t.plan union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.going_plans p where p.run_id = t.run_id and p.plan = t.plan and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.going_plans p where p.run_id = t.run_id and p.plan = t.plan and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.going_plans p where p.run_id = t.run_id and p.plan = t.plan and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.going_plans p where p.run_id = t.run_id and p.plan = t.plan) homes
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
revoke all on function public.going_plan_rows_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.going_plan_rows for each row execute function public.going_plan_rows_row_security_stamp();
alter table only "public"."going_plan_rows" enable row level security;
create policy dispatch_row_security on "public"."going_plan_rows" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."going_plan_rows" using (not (select public.dispatch_request_role()));
alter table "public"."going_plans" add column if not exists "project_key" text;
alter table "public"."going_plans" add column if not exists "owner" text;
alter table "public"."going_plans" add column if not exists "parties" text[];
alter table "public"."going_plans" add column if not exists "target_project_keys" text[];
alter table "public"."going_plans" add column if not exists "target_owner_required" boolean;
alter table "public"."going_plans" add column if not exists "target_parties" text[];
alter table "public"."going_plans" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
create or replace function public.going_plans_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.going_plans; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing) and (true) and not exists (select from public.going_runs p where p.id = t.run_id) then
  raise exception 'the named parent of going_plans is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.going_runs p where p.id = t.run_id for key share;
perform 1 from public.going_runs p where p.id = t.run_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.going_runs p where (p.id = t.run_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.going_runs p where p.id = t.run_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.going_runs p where p.id = t.run_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.going_runs p where (p.id = t.run_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.going_runs p where p.id = t.run_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.going_runs p where p.id = t.run_id) homes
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
revoke all on function public.going_plans_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.going_plans for each row execute function public.going_plans_row_security_stamp();
alter table only "public"."going_plans" enable row level security;
create policy dispatch_row_security on "public"."going_plans" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."going_plans" using (not (select public.dispatch_request_role()));
alter table "public"."going_request_posts" add column if not exists "project_key" text;
alter table "public"."going_request_posts" add column if not exists "owner" text;
alter table "public"."going_request_posts" add column if not exists "parties" text[];
alter table "public"."going_request_posts" add column if not exists "target_project_keys" text[];
alter table "public"."going_request_posts" add column if not exists "target_owner_required" boolean;
alter table "public"."going_request_posts" add column if not exists "target_parties" text[];
alter table "public"."going_request_posts" add column if not exists "reader_person" text;
alter table "public"."going_request_posts" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."going_request_posts" add column if not exists copied_reader_people text[];
create or replace function public.going_request_posts_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.going_request_posts; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing) and (true) and not exists (select from public.going_requests p where p.id = t.request_id) then
  raise exception 'the named parent of going_request_posts is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.going_requests p where p.id = t.request_id for key share;
if (tg_op = 'INSERT' or replacing) and (t.comment_id is not null) and not exists (select from public.comments p where p.id = t.comment_id) then
  raise exception 'the named parent of going_request_posts is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.comments p where p.id = t.comment_id for key share;
if (tg_op = 'INSERT' or replacing) and (t.message_id is not null) and not exists (select from public.messages p where p.id = t.message_id) then
  raise exception 'the named parent of going_request_posts is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.messages p where p.id = t.message_id for key share;
if (tg_op = 'INSERT' or replacing) and (t.comment_id is not null) and not exists (select from public.comments p where p.id = t.comment_id) then
  raise exception 'the named parent of going_request_posts is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.comments p where p.id = t.comment_id for key share;
if (tg_op = 'INSERT' or replacing) and (t.message_id is not null) and not exists (select from public.messages p where p.id = t.message_id) then
  raise exception 'the named parent of going_request_posts is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.messages p where p.id = t.message_id for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select p.project_key as project from public.comments p where p.id = t.comment_id union all select p.project_key as project from public.messages p where p.id = t.message_id union all select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(p.target_project_keys) as project from public.messages p where p.id = t.message_id) copied where project is not null and project <> '' order by project);
  if not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from public.comments p where p.id = t.comment_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.parties as parties from public.messages p where p.id = t.message_id and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select p.parties as parties from public.comments p where p.id = t.comment_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.parties as parties from public.messages p where p.id = t.message_id and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select p.parties as parties from public.comments p where p.id = t.comment_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.parties as parties from public.messages p where p.id = t.message_id and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select p.project_key as project from public.comments p where p.id = t.comment_id union all select p.project_key as project from public.messages p where p.id = t.message_id union all select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(p.target_project_keys) as project from public.messages p where p.id = t.message_id) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.comments p where p.id = t.comment_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.parties as parties from public.messages p where p.id = t.message_id and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.comments p where p.id = t.comment_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.parties as parties from public.messages p where p.id = t.message_id and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.comments p where p.id = t.comment_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.parties as parties from public.messages p where p.id = t.message_id and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.going_requests p where p.id = t.request_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.going_requests p where p.id = t.request_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.going_requests p where p.id = t.request_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.going_requests p where p.id = t.request_id) homes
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
revoke all on function public.going_request_posts_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.going_request_posts for each row execute function public.going_request_posts_row_security_stamp();
alter table only "public"."going_request_posts" enable row level security;
create policy dispatch_row_security on "public"."going_request_posts" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."going_request_posts" using (not (select public.dispatch_request_role()));
alter table "public"."going_requests" add column if not exists "project_key" text;
alter table "public"."going_requests" add column if not exists "owner" text;
alter table "public"."going_requests" add column if not exists "parties" text[];
alter table "public"."going_requests" add column if not exists "target_project_keys" text[];
alter table "public"."going_requests" add column if not exists "target_owner_required" boolean;
alter table "public"."going_requests" add column if not exists "target_parties" text[];
alter table "public"."going_requests" add column if not exists "reader_person" text;
alter table "public"."going_requests" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."going_requests" add column if not exists writer_project text, add column if not exists writer_person text, add column if not exists writer_recorded boolean, add column if not exists writer_decides boolean, add column if not exists writer_project_known boolean, add column if not exists writer_origin text, add column if not exists recipient_project text;
alter table "public"."going_requests" add column if not exists copied_reader_people text[];
create or replace function public.going_requests_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.going_requests; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := (new.author is distinct from old.author or new.project is distinct from old.project or new.words is distinct from old.words); copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if tg_op = 'INSERT' or replacing then
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.author)->>'project';
    new.writer_person := case when (t.author)->>'kind' = 'user' then (t.author)->>'id' end;
    new.writer_recorded := false;
  end if;
end if;
t := new;
select * into writer from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (null::text)::text);
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := writer.writer_project;
  new.writer_project_known := writer.writer_project_known;
  new.recipient_project := writer.recipient_project;
end if;
t := new;
perform 1 from public.projects p where p.key = t.project and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.key = any(public.dispatch_viewer_projects())) for key share;
perform 1 from public.going_request_posts p where p.request_id = t.id for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select p.reader_person as person from public.going_request_posts p where p.request_id = t.id and p.reader_person is not null) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (true) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(p.target_project_keys) as project from public.going_request_posts p where p.request_id = t.id) copied where project is not null and project <> '' order by project);
  if not (not exists (select from public.going_request_posts p where (p.request_id = t.id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (true) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.going_request_posts p where p.request_id = t.id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_request_posts p where p.request_id = t.id and p.reader_person is not null union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.going_request_posts p where p.request_id = t.id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_request_posts p where p.request_id = t.id and p.reader_person is not null union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select p.target_parties as parties from public.going_request_posts p where p.request_id = t.id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_request_posts p where p.request_id = t.id and p.reader_person is not null union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.going_request_posts p where (p.request_id = t.id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(p.target_project_keys) as project from public.going_request_posts p where p.request_id = t.id) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.going_request_posts p where p.request_id = t.id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_request_posts p where p.request_id = t.id and p.reader_person is not null) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.going_request_posts p where p.request_id = t.id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_request_posts p where p.request_id = t.id and p.reader_person is not null) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.going_request_posts p where p.request_id = t.id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_request_posts p where p.request_id = t.id and p.reader_person is not null) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person union all select person from (select p.reader_person as person from public.going_request_posts p where p.request_id = t.id and p.reader_person is not null) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (case when p.key is null and null::text is null then null::boolean else false end)::boolean as writer_decides, (case when p.key is null and null::text is null then 'unknown' else 'parent' end)::text as writer_origin from public.projects p where p.key = t.project and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.key = any(public.dispatch_viewer_projects())) union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (null::text)::text) writer union all select 2 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.going_request_posts p where (p.request_id = t.id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (case when p.key is null and null::text is null then null::boolean else false end)::boolean as writer_decides, (case when p.key is null and null::text is null then 'unknown' else 'parent' end)::text as writer_origin from public.projects p where p.key = t.project and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.key = any(public.dispatch_viewer_projects())) union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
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
revoke all on function public.going_requests_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.going_requests for each row execute function public.going_requests_row_security_stamp();
alter table only "public"."going_requests" enable row level security;
create policy dispatch_row_security on "public"."going_requests" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."going_requests" using (not (select public.dispatch_request_role()));
alter table "public"."going_run_events" add column if not exists "project_key" text;
alter table "public"."going_run_events" add column if not exists "owner" text;
alter table "public"."going_run_events" add column if not exists "parties" text[];
alter table "public"."going_run_events" add column if not exists "target_project_keys" text[];
alter table "public"."going_run_events" add column if not exists "target_owner_required" boolean;
alter table "public"."going_run_events" add column if not exists "target_parties" text[];
alter table "public"."going_run_events" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
create or replace function public.going_run_events_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.going_run_events; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing) and (true) and not exists (select from public.going_runs p where p.id = t.run_id) then
  raise exception 'the named parent of going_run_events is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.going_runs p where p.id = t.run_id for key share;
perform 1 from public.going_runs p where p.id = t.run_id for key share;
perform 1 from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan' for key share;
perform 1 from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan' for key share;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select p.project_key as project from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan' union all select unnest(p.target_project_keys) as project from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan') copied where project is not null and project <> '' order by project);
  if not (not exists (select from public.going_plans p where (t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.going_plans p where (t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan' and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan' and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select p.parties as parties from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan' and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan' and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select p.parties as parties from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan' and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan' and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.going_runs p where (p.id = t.run_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.going_plans p where (t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.going_plans p where (t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.going_runs p where p.id = t.run_id union all select unnest(t.copied_project_keys) as project union all select project from (select p.project_key as project from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan' union all select unnest(p.target_project_keys) as project from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan') source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan' and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan' and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan' and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan' and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan' and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.going_plans p where t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan' and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.going_runs p where p.id = t.run_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.going_runs p where (p.id = t.run_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.going_plans p where (t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.going_plans p where (t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.going_runs p where p.id = t.run_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.going_runs p where p.id = t.run_id) homes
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
revoke all on function public.going_run_events_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.going_run_events for each row execute function public.going_run_events_row_security_stamp();
alter table only "public"."going_run_events" enable row level security;
create policy dispatch_row_security on "public"."going_run_events" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."going_run_events" using (not (select public.dispatch_request_role()));
alter table only "public"."going_run_grants" enable row level security;
create policy dispatch_row_security on "public"."going_run_grants" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."going_run_grants" using (not (select public.dispatch_request_role()));
alter table "public"."going_run_steps" add column if not exists "project_key" text;
alter table "public"."going_run_steps" add column if not exists "owner" text;
alter table "public"."going_run_steps" add column if not exists "parties" text[];
alter table "public"."going_run_steps" add column if not exists "target_project_keys" text[];
alter table "public"."going_run_steps" add column if not exists "target_owner_required" boolean;
alter table "public"."going_run_steps" add column if not exists "target_parties" text[];
alter table "public"."going_run_steps" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
create or replace function public.going_run_steps_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.going_run_steps; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing) and (true) and not exists (select from public.going_runs p where p.id = t.run_id) then
  raise exception 'the named parent of going_run_steps is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.going_runs p where p.id = t.run_id for key share;
perform 1 from public.going_runs p where p.id = t.run_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.going_runs p where (p.id = t.run_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.going_runs p where p.id = t.run_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.going_runs p where p.id = t.run_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.going_runs p where (p.id = t.run_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.going_runs p where p.id = t.run_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.going_runs p where p.id = t.run_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.going_runs p where p.id = t.run_id) homes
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
revoke all on function public.going_run_steps_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.going_run_steps for each row execute function public.going_run_steps_row_security_stamp();
alter table only "public"."going_run_steps" enable row level security;
create policy dispatch_row_security on "public"."going_run_steps" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."going_run_steps" using (not (select public.dispatch_request_role()));
alter table "public"."going_runs" add column if not exists "project_key" text;
alter table "public"."going_runs" add column if not exists "owner" text;
alter table "public"."going_runs" add column if not exists "parties" text[];
alter table "public"."going_runs" add column if not exists "target_project_keys" text[];
alter table "public"."going_runs" add column if not exists "target_owner_required" boolean;
alter table "public"."going_runs" add column if not exists "target_parties" text[];
alter table "public"."going_runs" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."going_runs" add column if not exists writer_project text, add column if not exists writer_person text, add column if not exists writer_recorded boolean, add column if not exists writer_decides boolean, add column if not exists writer_project_known boolean, add column if not exists writer_origin text, add column if not exists recipient_project text;
create or replace function public.going_runs_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.going_runs; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := (new.context is distinct from old.context or new.issues is distinct from old.issues or new.words is distinct from old.words); copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if tg_op = 'INSERT' or replacing then
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (jsonb_build_object('kind', 'user', 'id', t.author_login))->>'project';
    new.writer_person := case when (jsonb_build_object('kind', 'user', 'id', t.author_login))->>'kind' = 'user' then (jsonb_build_object('kind', 'user', 'id', t.author_login))->>'id' end;
    new.writer_recorded := false;
  end if;
end if;
t := new;
select * into writer from public.dispatch_writer_keys((jsonb_build_object('kind', 'user', 'id', t.author_login))::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), ('person:' || t.author_login)::text, (null::text)::text);
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := writer.writer_project;
  new.writer_project_known := writer.writer_project_known;
  new.recipient_project := writer.recipient_project;
end if;
t := new;
perform 1 from public.issues p where p.key = t.context ->> 'issue' and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.project_key = any(public.dispatch_viewer_projects())) for key share;
perform 1 from public.projects p where p.key = t.context ->> 'project' and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.key = any(public.dispatch_viewer_projects())) for key share;
perform 1 from public.issues p where p.key = any(t.issues) for key share;
perform 1 from public.going_runs p where p.id = t.continues for key share;
perform 1 from public.going_runs p where p.id = t.continues for key share;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select p.project_key as project from public.issues p where p.key = any(t.issues) union all select p.project_key as project from public.going_runs p where p.id = t.continues union all select unnest(p.target_project_keys) as project from public.going_runs p where p.id = t.continues) copied where project is not null and project <> '' order by project);
  if not (not exists (select from public.issues p where (p.key = any(t.issues)) and (p.project_key is null)) and not exists (select from public.going_runs p where (p.id = t.continues) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.going_runs p where (p.id = t.continues) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from public.going_runs p where p.id = t.continues and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.going_runs p where p.id = t.continues and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select p.parties as parties from public.going_runs p where p.id = t.continues and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.going_runs p where p.id = t.continues and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select p.parties as parties from public.going_runs p where p.id = t.continues and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.going_runs p where p.id = t.continues and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.issues p where (p.key = any(t.issues)) and (p.project_key is null)) and not exists (select from public.going_runs p where (p.id = t.continues) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.going_runs p where (p.id = t.continues) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select p.project_key as project from public.issues p where p.key = any(t.issues) union all select p.project_key as project from public.going_runs p where p.id = t.continues union all select unnest(p.target_project_keys) as project from public.going_runs p where p.id = t.continues) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.going_runs p where p.id = t.continues and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.going_runs p where p.id = t.continues and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.going_runs p where p.id = t.continues and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.going_runs p where p.id = t.continues and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.going_runs p where p.id = t.continues and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.going_runs p where p.id = t.continues and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (case when p.project_key is null and null::text is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and null::text is null then 'unknown' else 'parent' end)::text as writer_origin from public.issues p where p.key = t.context ->> 'issue' and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.project_key = any(public.dispatch_viewer_projects())) union all select 1 as place, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (case when p.key is null and null::text is null then null::boolean else false end)::boolean as writer_decides, (case when p.key is null and null::text is null then 'unknown' else 'parent' end)::text as writer_origin from public.projects p where p.key = t.context ->> 'project' and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.key = any(public.dispatch_viewer_projects())) union all select 2 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from public.dispatch_writer_keys((jsonb_build_object('kind', 'user', 'id', t.author_login))::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), ('person:' || t.author_login)::text, (null::text)::text) writer union all select 3 as place, (null::text)::text as project, ('person:' || t.author_login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.author_login)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.issues p where (p.key = any(t.issues)) and (p.project_key is null)) and not exists (select from public.going_runs p where (p.id = t.continues) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.going_runs p where (p.id = t.continues) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (case when p.project_key is null and null::text is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and null::text is null then 'unknown' else 'parent' end)::text as writer_origin from public.issues p where p.key = t.context ->> 'issue' and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.project_key = any(public.dispatch_viewer_projects())) union all select 1 as place, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (case when p.key is null and null::text is null then null::boolean else false end)::boolean as writer_decides, (case when p.key is null and null::text is null then 'unknown' else 'parent' end)::text as writer_origin from public.projects p where p.key = t.context ->> 'project' and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.key = any(public.dispatch_viewer_projects())) union all select 2 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 3 as place, (null::text)::text as project, ('person:' || t.author_login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.author_login)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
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
revoke all on function public.going_runs_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.going_runs for each row execute function public.going_runs_row_security_stamp();
alter table only "public"."going_runs" enable row level security;
create policy dispatch_row_security on "public"."going_runs" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."going_runs" using (not (select public.dispatch_request_role()));
alter table "public"."handoffs" add column if not exists "project_key" text;
create or replace function public.handoffs_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.handoffs; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing) and (t.issue_key is not null) and not exists (select from public.issues p where p.key = t.issue_key) then
  raise exception 'the named parent of handoffs is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.issues p where p.key = t.issue_key for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.handoffs_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.handoffs for each row execute function public.handoffs_row_security_stamp();
alter table only "public"."handoffs" enable row level security;
create policy dispatch_row_security on "public"."handoffs" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."handoffs" using (not (select public.dispatch_request_role()));
alter table "public"."issue_component_members" add column if not exists "project_key" text;
create or replace function public.issue_component_members_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.issue_component_members; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
perform 1 from public.issues p where p.key = t.issue_key for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.issue_component_members_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.issue_component_members for each row execute function public.issue_component_members_row_security_stamp();
alter table only "public"."issue_component_members" enable row level security;
create policy dispatch_row_security on "public"."issue_component_members" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."issue_component_members" using (not (select public.dispatch_request_role()));
alter table "public"."issue_components" add column if not exists "project_key" text;
create or replace function public.issue_components_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.issue_components; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
perform 1 from public.issues p where p.key = t.issue_key for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.issue_components_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.issue_components for each row execute function public.issue_components_row_security_stamp();
alter table only "public"."issue_components" enable row level security;
create policy dispatch_row_security on "public"."issue_components" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."issue_components" using (not (select public.dispatch_request_role()));
alter table "public"."item_person_mentions" add column if not exists "project_key" text;
alter table "public"."item_person_mentions" add column if not exists "owner" text;
alter table "public"."item_person_mentions" add column if not exists "parties" text[];
alter table "public"."item_person_mentions" add column if not exists "target_project_keys" text[];
alter table "public"."item_person_mentions" add column if not exists "target_owner_required" boolean;
alter table "public"."item_person_mentions" add column if not exists "target_parties" text[];
alter table "public"."item_person_mentions" add column if not exists "reader_person" text;
alter table "public"."item_person_mentions" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."item_person_mentions" add column if not exists copied_reader_people text[];
create or replace function public.item_person_mentions_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.item_person_mentions; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.comments p where p.id = t.comment_id for key share;
perform 1 from public.asks p where p.id = t.ask_id for key share;
perform 1 from public.messages p where p.id = t.message_id for key share;
perform 1 from public.comments p where p.id = t.comment_id for key share;
perform 1 from public.asks p where p.id = t.ask_id for key share;
perform 1 from public.messages p where p.id = t.message_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.asks p where (p.id = t.ask_id) and (p.project_key is null and p.owner is null)) and not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(p.target_project_keys) as project from public.messages p where p.id = t.message_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id union all select 1 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id union all select 2 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where p.id = t.message_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.asks p where (p.id = t.ask_id) and (p.project_key is null and p.owner is null)) and not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(p.target_project_keys) as project from public.messages p where p.id = t.message_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id union all select 1 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id union all select 2 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where p.id = t.message_id) homes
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
revoke all on function public.item_person_mentions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.item_person_mentions for each row execute function public.item_person_mentions_row_security_stamp();
alter table only "public"."item_person_mentions" enable row level security;
create policy dispatch_row_security on "public"."item_person_mentions" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."item_person_mentions" using (not (select public.dispatch_request_role()));
alter table "public"."kept_delivery_expiries" add column if not exists "project_key" text;
alter table "public"."kept_delivery_expiries" add column if not exists "owner" text;
alter table "public"."kept_delivery_expiries" add column if not exists "parties" text[];
alter table "public"."kept_delivery_expiries" add column if not exists "target_project_keys" text[];
alter table "public"."kept_delivery_expiries" add column if not exists "target_owner_required" boolean;
alter table "public"."kept_delivery_expiries" add column if not exists "target_parties" text[];
alter table "public"."kept_delivery_expiries" add column if not exists "reader_person" text;
alter table "public"."kept_delivery_expiries" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."kept_delivery_expiries" add column if not exists copied_reader_people text[];
create or replace function public.kept_delivery_expiries_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.kept_delivery_expiries; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.comments p where t.post_kind = 'comment' and p.id = t.post_id for key share;
perform 1 from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id for key share;
perform 1 from public.comments p where t.post_kind = 'comment' and p.id = t.post_id for key share;
perform 1 from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (t.post_kind = 'comment' and p.id = t.post_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.post_kind in ('message', 'broadcast') and p.id = t.post_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where t.post_kind = 'comment' and p.id = t.post_id union all select unnest(p.target_project_keys) as project from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id union all select 1 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.comments p where (t.post_kind = 'comment' and p.id = t.post_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.post_kind in ('message', 'broadcast') and p.id = t.post_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where t.post_kind = 'comment' and p.id = t.post_id union all select unnest(p.target_project_keys) as project from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.post_kind = 'comment' and p.id = t.post_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where t.post_kind = 'comment' and p.id = t.post_id union all select 1 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id) homes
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
revoke all on function public.kept_delivery_expiries_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.kept_delivery_expiries for each row execute function public.kept_delivery_expiries_row_security_stamp();
alter table only "public"."kept_delivery_expiries" enable row level security;
create policy dispatch_row_security on "public"."kept_delivery_expiries" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."kept_delivery_expiries" using (not (select public.dispatch_request_role()));
alter table only "public"."key_fills" enable row level security;
create policy dispatch_row_security on "public"."key_fills" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."key_fills" using (not (select public.dispatch_request_role()));
alter table "public"."legion_current" add column if not exists "project" text;
alter table only "public"."legion_current" enable row level security;
create policy dispatch_row_security on "public"."legion_current" to dispatch_app using (("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and ((select public.dispatch_viewer_open()))))) with check (("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."legion_current" using (not (select public.dispatch_request_role()));
alter table "public"."legion_event_cursors" add column if not exists "project" text;
alter table only "public"."legion_event_cursors" enable row level security;
create policy dispatch_row_security on "public"."legion_event_cursors" to dispatch_app using (("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and ((select public.dispatch_viewer_open()))))) with check (("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."legion_event_cursors" using (not (select public.dispatch_request_role()));
alter table "public"."legion_event_parts" add column if not exists "project" text;
alter table only "public"."legion_event_parts" enable row level security;
create policy dispatch_row_security on "public"."legion_event_parts" to dispatch_app using (("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and ((select public.dispatch_viewer_open()))))) with check (("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."legion_event_parts" using (not (select public.dispatch_request_role()));
alter table "public"."legion_observations" add column if not exists "project" text;
alter table only "public"."legion_observations" enable row level security;
create policy dispatch_row_security on "public"."legion_observations" to dispatch_app using (("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and ((select public.dispatch_viewer_open()))))) with check (("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."legion_observations" using (not (select public.dispatch_request_role()));
alter table "public"."legion_reads" add column if not exists "project" text;
alter table only "public"."legion_reads" enable row level security;
create policy dispatch_row_security on "public"."legion_reads" to dispatch_app using (("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and ((select public.dispatch_viewer_open()))))) with check (("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."legion_reads" using (not (select public.dispatch_request_role()));
alter table "public"."legion_settings" add column if not exists "project" text;
alter table only "public"."legion_settings" enable row level security;
create policy dispatch_row_security on "public"."legion_settings" to dispatch_app using (("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and ((select public.dispatch_viewer_open()))))) with check (("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."legion_settings" using (not (select public.dispatch_request_role()));
alter table "public"."meaning_vectors" add column if not exists "project_key" text;
alter table only "public"."meaning_vectors" enable row level security;
create policy dispatch_row_security on "public"."meaning_vectors" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."meaning_vectors" using (not (select public.dispatch_request_role()));
alter table only "public"."meaning_vectors_default" enable row level security;
create policy dispatch_row_security on "public"."meaning_vectors_default" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."meaning_vectors_default" using (not (select public.dispatch_request_role()));
alter table only "public"."meaning_vectors_fill" enable row level security;
create policy dispatch_row_security on "public"."meaning_vectors_fill" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."meaning_vectors_fill" using (not (select public.dispatch_request_role()));
alter table only "public"."meaning_vectors_owner_repairs" enable row level security;
create policy dispatch_row_security on "public"."meaning_vectors_owner_repairs" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."meaning_vectors_owner_repairs" using (not (select public.dispatch_request_role()));
alter table "public"."message_block_state" add column if not exists "project_key" text;
alter table "public"."message_block_state" add column if not exists "owner" text;
alter table "public"."message_block_state" add column if not exists "parties" text[];
alter table "public"."message_block_state" add column if not exists "target_project_keys" text[];
alter table "public"."message_block_state" add column if not exists "target_owner_required" boolean;
alter table "public"."message_block_state" add column if not exists "target_parties" text[];
alter table "public"."message_block_state" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
create or replace function public.message_block_state_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.message_block_state; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.messages p where p.id = t.message_id for key share;
perform 1 from public.messages p where p.id = t.message_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.messages p where p.id = t.message_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where p.id = t.message_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.messages p where p.id = t.message_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where p.id = t.message_id) homes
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
revoke all on function public.message_block_state_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.message_block_state for each row execute function public.message_block_state_row_security_stamp();
alter table only "public"."message_block_state" enable row level security;
create policy dispatch_row_security on "public"."message_block_state" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."message_block_state" using (not (select public.dispatch_request_role()));
alter table "public"."message_blocks" add column if not exists "project_key" text;
alter table "public"."message_blocks" add column if not exists "owner" text;
alter table "public"."message_blocks" add column if not exists "parties" text[];
alter table "public"."message_blocks" add column if not exists "target_project_keys" text[];
alter table "public"."message_blocks" add column if not exists "target_owner_required" boolean;
alter table "public"."message_blocks" add column if not exists "target_parties" text[];
alter table "public"."message_blocks" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
create or replace function public.message_blocks_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.message_blocks; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.messages p where p.id = t.message_id for key share;
perform 1 from public.messages p where p.id = t.message_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.messages p where p.id = t.message_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where p.id = t.message_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.messages p where p.id = t.message_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where p.id = t.message_id) homes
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
revoke all on function public.message_blocks_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.message_blocks for each row execute function public.message_blocks_row_security_stamp();
alter table only "public"."message_blocks" enable row level security;
create policy dispatch_row_security on "public"."message_blocks" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."message_blocks" using (not (select public.dispatch_request_role()));
alter table "public"."message_deliveries" add column if not exists "project_key" text;
alter table "public"."message_deliveries" add column if not exists "owner" text;
alter table "public"."message_deliveries" add column if not exists "parties" text[];
alter table "public"."message_deliveries" add column if not exists "target_project_keys" text[];
alter table "public"."message_deliveries" add column if not exists "target_owner_required" boolean;
alter table "public"."message_deliveries" add column if not exists "target_parties" text[];
alter table "public"."message_deliveries" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
create or replace function public.message_deliveries_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.message_deliveries; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := (new.message_id is distinct from old.message_id); copy_replacing := (new.message_id is distinct from old.message_id); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.messages p where p.id = t.message_id for key share;
perform 1 from public.messages p where p.id = t.message_id for key share;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(p.target_project_keys) as project from public.messages p where p.id = t.message_id) copied where project is not null and project <> '' order by project);
  if not (not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if new.error is not null then
  if tg_op = 'INSERT' or new.error is distinct from old.error or new.error_author is distinct from old.error_author then
    new.copied_project_keys := coalesce((select array_agg(distinct project order by project) from unnest(new.copied_project_keys || array[coalesce(public.dispatch_viewer_project(), new.error_author->>'project', (select held.project_key from public.agent_sessions held where new.error_author->>'kind' = 'session' and held.id = new.error_author->>'id' and held.placed_by_broker), '')]) project where project is distinct from ''), '{}');
    t := new;
  end if;
end if;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(p.target_project_keys) as project from public.messages p where p.id = t.message_id) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where p.id = t.message_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties ) homes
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
revoke all on function public.message_deliveries_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.message_deliveries for each row execute function public.message_deliveries_row_security_stamp();
alter table only "public"."message_deliveries" enable row level security;
create policy dispatch_row_security on "public"."message_deliveries" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."message_deliveries" using (not (select public.dispatch_request_role()));
alter table "public"."message_send_request_keys" add column if not exists "project_key" text;
alter table "public"."message_send_request_keys" add column if not exists "owner" text;
alter table "public"."message_send_request_keys" add column if not exists "parties" text[];
alter table "public"."message_send_request_keys" add column if not exists "target_project_keys" text[];
alter table "public"."message_send_request_keys" add column if not exists "target_owner_required" boolean;
alter table "public"."message_send_request_keys" add column if not exists "target_parties" text[];
alter table "public"."message_send_request_keys" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
create or replace function public.message_send_request_keys_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.message_send_request_keys; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.messages p where p.id = t.message_id for key share;
perform 1 from public.messages p where p.id = t.message_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.messages p where p.id = t.message_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where p.id = t.message_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.messages p where p.id = t.message_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where p.id = t.message_id) homes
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
revoke all on function public.message_send_request_keys_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.message_send_request_keys for each row execute function public.message_send_request_keys_row_security_stamp();
alter table only "public"."message_send_request_keys" enable row level security;
create policy dispatch_row_security on "public"."message_send_request_keys" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."message_send_request_keys" using (not (select public.dispatch_request_role()));
alter table "public"."messages" add column if not exists "project_key" text;
alter table "public"."messages" add column if not exists "owner" text;
alter table "public"."messages" add column if not exists "parties" text[];
alter table "public"."messages" add column if not exists "target_project_keys" text[];
alter table "public"."messages" add column if not exists "target_owner_required" boolean;
alter table "public"."messages" add column if not exists "target_parties" text[];
alter table "public"."messages" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."messages" add column if not exists writer_project text, add column if not exists writer_person text, add column if not exists writer_recorded boolean, add column if not exists writer_decides boolean, add column if not exists writer_project_known boolean, add column if not exists writer_origin text, add column if not exists recipient_project text;
create or replace function public.messages_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.messages; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := (new.author is distinct from old.author or new.body is distinct from old.body or new.issue_key is distinct from old.issue_key or new.target is distinct from old.target or new.in_reply_to is distinct from old.in_reply_to or new.replies_to_quote is distinct from old.replies_to_quote or new.replies_to_block is distinct from old.replies_to_block); copy_replacing := (new.in_reply_to is distinct from old.in_reply_to or new.replies_to_quote is distinct from old.replies_to_quote or new.replies_to_block is distinct from old.replies_to_block); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if tg_op = 'INSERT' or replacing then
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.author)->>'project';
    new.writer_person := case when (t.author)->>'kind' = 'user' then (t.author)->>'id' end;
    new.writer_recorded := false;
  end if;
end if;
t := new;
select * into writer from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (t.target)::text);
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := writer.writer_project;
  new.writer_project_known := writer.writer_project_known;
  new.recipient_project := writer.recipient_project;
end if;
if replacing then new.previous_project_key := old.project_key; new.previous_parties := old.parties; end if;
t := new;
if (tg_op = 'INSERT' or replacing) and (t.issue_key is not null) and not exists (select from public.issues p where p.key = t.issue_key) then
  raise exception 'the named parent of messages is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.issues p where p.key = t.issue_key for key share;
perform 1 from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to for key share;
perform 1 from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to for key share;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select p.project_key as project from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to union all select unnest(p.target_project_keys) as project from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to) copied where project is not null and project <> '' order by project);
  if not (not exists (select from public.messages p where ((t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where ((t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select p.parties as parties from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select p.parties as parties from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.messages p where ((t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where ((t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select p.project_key as project from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to union all select unnest(p.target_project_keys) as project from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.parties as parties from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to and p.project_key is null and p.owner is not null union all select p.target_parties as parties from public.messages p where (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (case when p.project_key is null and null::text is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and null::text is null then 'unknown' else 'parent' end)::text as writer_origin from public.issues p where p.key = t.issue_key union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (t.target)::text) writer union all select 2 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.messages p where ((t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where ((t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (case when p.project_key is null and null::text is null then null::boolean else false end)::boolean as writer_decides, (case when p.project_key is null and null::text is null then 'unknown' else 'parent' end)::text as writer_origin from public.issues p where p.key = t.issue_key union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then 'session:' || (t.author ->> 'id') when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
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
create or replace trigger zz_row_security_stamp before insert or update on public.messages for each row execute function public.messages_row_security_stamp();
alter table only "public"."messages" enable row level security;
create policy dispatch_row_security on "public"."messages" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."messages" using (not (select public.dispatch_request_role()));
alter table "public"."outbox_role_copy_expiries" add column if not exists "project_key" text;
alter table "public"."outbox_role_copy_expiries" add column if not exists "owner" text;
alter table "public"."outbox_role_copy_expiries" add column if not exists "parties" text[];
alter table "public"."outbox_role_copy_expiries" add column if not exists "target_project_keys" text[];
alter table "public"."outbox_role_copy_expiries" add column if not exists "target_owner_required" boolean;
alter table "public"."outbox_role_copy_expiries" add column if not exists "target_parties" text[];
alter table "public"."outbox_role_copy_expiries" add column if not exists "reader_person" text;
alter table "public"."outbox_role_copy_expiries" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."outbox_role_copy_expiries" add column if not exists copied_reader_people text[];
create or replace function public.outbox_role_copy_expiries_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.outbox_role_copy_expiries; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.events p where p.id = t.event_id for key share;
perform 1 from public.events p where p.id = t.event_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.events p where (p.id = t.event_id) and ((p.subject_project is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.events p where p.id = t.event_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.events p where p.id = t.event_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.events p where p.id = t.event_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.events p where p.id = t.event_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.events p where p.id = t.event_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.events p where p.id = t.event_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.events p where p.id = t.event_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.events p where p.id = t.event_id and p.reader_person is not null union all select p.reader_person as person from public.events p where p.id = t.event_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.events p where p.id = t.event_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.events p where (p.id = t.event_id) and ((p.subject_project is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.events p where p.id = t.event_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.events p where p.id = t.event_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.events p where p.id = t.event_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.events p where p.id = t.event_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.events p where p.id = t.event_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.events p where p.id = t.event_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.events p where p.id = t.event_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.events p where p.id = t.event_id and p.reader_person is not null union all select p.reader_person as person from public.events p where p.id = t.event_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.events p where p.id = t.event_id) homes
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
revoke all on function public.outbox_role_copy_expiries_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.outbox_role_copy_expiries for each row execute function public.outbox_role_copy_expiries_row_security_stamp();
alter table only "public"."outbox_role_copy_expiries" enable row level security;
create policy dispatch_row_security on "public"."outbox_role_copy_expiries" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."outbox_role_copy_expiries" using (not (select public.dispatch_request_role()));
alter table "public"."podview_metric_cache" add column if not exists "project_key" text;
alter table "public"."podview_metric_cache" add column if not exists "owner" text;
alter table "public"."podview_metric_cache" add column if not exists "parties" text[];
create or replace function public.podview_metric_cache_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.podview_metric_cache; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.agent_sessions p where p.id = t.session_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.agent_sessions p where p.id = t.session_id union all select 1 as place, (null::text)::text as project, ('session:' || t.session_id)::text as owner, (array(select distinct person from unnest(array[('session:' || t.session_id)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.agent_sessions p where p.id = t.session_id union all select 1 as place, (null::text)::text as project, ('session:' || t.session_id)::text as owner, (array(select distinct person from unnest(array[('session:' || t.session_id)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.podview_metric_cache_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.podview_metric_cache for each row execute function public.podview_metric_cache_row_security_stamp();
alter table only "public"."podview_metric_cache" enable row level security;
create policy dispatch_row_security on "public"."podview_metric_cache" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."podview_metric_cache" using (not (select public.dispatch_request_role()));
alter table only "public"."podview_metric_refreshes" enable row level security;
create policy dispatch_row_security on "public"."podview_metric_refreshes" to dispatch_app using (true) with check (true);
create policy dispatch_other_roles on "public"."podview_metric_refreshes" using (not (select public.dispatch_request_role()));
alter table "public"."post_body_history" add column if not exists "project_key" text;
alter table "public"."post_body_history" add column if not exists "owner" text;
alter table "public"."post_body_history" add column if not exists "parties" text[];
alter table "public"."post_body_history" add column if not exists "target_project_keys" text[];
alter table "public"."post_body_history" add column if not exists "target_owner_required" boolean;
alter table "public"."post_body_history" add column if not exists "target_parties" text[];
alter table "public"."post_body_history" add column if not exists "reader_person" text;
alter table "public"."post_body_history" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."post_body_history" add column if not exists copied_reader_people text[];
create or replace function public.post_body_history_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.post_body_history; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := (new.comment_id is distinct from old.comment_id or new.message_id is distinct from old.message_id or new.body is distinct from old.body); copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.comments p where p.id = t.comment_id for key share;
perform 1 from public.messages p where p.id = t.message_id for key share;
perform 1 from public.comments p where p.id = t.comment_id for key share;
perform 1 from public.messages p where p.id = t.message_id for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(p.target_project_keys) as project from public.messages p where p.id = t.message_id) copied where project is not null and project <> '' order by project);
  if not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(p.target_project_keys) as project from public.comments p where p.id = t.comment_id union all select unnest(p.target_project_keys) as project from public.messages p where p.id = t.message_id) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.comments p where p.id = t.comment_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person union all select person from (select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id = t.comment_id and p.reader_person is not null) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id = t.comment_id union all select 1 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where p.id = t.message_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (p.id = t.comment_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties ) homes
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
revoke all on function public.post_body_history_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.post_body_history for each row execute function public.post_body_history_row_security_stamp();
alter table only "public"."post_body_history" enable row level security;
create policy dispatch_row_security on "public"."post_body_history" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."post_body_history" using (not (select public.dispatch_request_role()));
alter table "public"."project_access" add column if not exists "project_key" text;
alter table only "public"."project_access" enable row level security;
create policy dispatch_row_security on "public"."project_access" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."project_access" using (not (select public.dispatch_request_role()));
alter table "public"."project_access_changes" add column if not exists "project_key" text;
alter table "public"."project_access_changes" add column if not exists "reader_person" text;
alter table "public"."project_access_changes" add column if not exists copied_reader_people text[];
create or replace function public.project_access_changes_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.project_access_changes; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
perform 1 from public.events p where p.id = t.event_id for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.events p where p.id = t.event_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.events p where p.id = t.event_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.events p where p.id = t.event_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.events p where p.id = t.event_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.project_access_changes_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.project_access_changes for each row execute function public.project_access_changes_row_security_stamp();
alter table only "public"."project_access_changes" enable row level security;
create policy dispatch_row_security on "public"."project_access_changes" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[])))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))));
create policy dispatch_other_roles on "public"."project_access_changes" using (not (select public.dispatch_request_role()));
alter table "public"."project_controllers" add column if not exists "project_key" text;
alter table only "public"."project_controllers" enable row level security;
create policy dispatch_row_security on "public"."project_controllers" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."project_controllers" using (not (select public.dispatch_request_role()));
alter table "public"."project_privacy_acks" add column if not exists "project_key" text;
alter table only "public"."project_privacy_acks" enable row level security;
create policy dispatch_row_security on "public"."project_privacy_acks" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."project_privacy_acks" using (not (select public.dispatch_request_role()));
alter table "public"."project_privacy_preparations" add column if not exists "project_key" text;
alter table only "public"."project_privacy_preparations" enable row level security;
create policy dispatch_row_security on "public"."project_privacy_preparations" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."project_privacy_preparations" using (not (select public.dispatch_request_role()));
alter table "public"."project_rank_orders" add column if not exists "project_key" text;
alter table only "public"."project_rank_orders" enable row level security;
create policy dispatch_row_security on "public"."project_rank_orders" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."project_rank_orders" using (not (select public.dispatch_request_role()));
alter table "public"."project_role_holder_marks" add column if not exists "project_key" text;
alter table only "public"."project_role_holder_marks" enable row level security;
create policy dispatch_row_security on "public"."project_role_holder_marks" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."project_role_holder_marks" using (not (select public.dispatch_request_role()));
alter table "public"."projects" add column if not exists "key" text;
alter table only "public"."projects" enable row level security;
create policy dispatch_row_security on "public"."projects" to dispatch_app using (("key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("key" is null and ((select public.dispatch_viewer_open()))))) with check (("key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."projects" using (not (select public.dispatch_request_role()));
alter table only "public"."push_deliveries" enable row level security;
create policy dispatch_row_security on "public"."push_deliveries" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."push_deliveries" using (not (select public.dispatch_request_role()));
alter table only "public"."push_subscriptions" enable row level security;
create policy dispatch_row_security on "public"."push_subscriptions" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."push_subscriptions" using (not (select public.dispatch_request_role()));
alter table "public"."push_waits" add column if not exists "project_key" text;
alter table "public"."push_waits" add column if not exists "owner" text;
alter table "public"."push_waits" add column if not exists "parties" text[];
alter table "public"."push_waits" add column if not exists "reader_person" text;
alter table "public"."push_waits" add column if not exists copied_reader_people text[];
create or replace function public.push_waits_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.push_waits; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.asks p where p.id = t.ask_id for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.push_waits_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.push_waits for each row execute function public.push_waits_row_security_stamp();
alter table only "public"."push_waits" enable row level security;
create policy dispatch_row_security on "public"."push_waits" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[])))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))));
create policy dispatch_other_roles on "public"."push_waits" using (not (select public.dispatch_request_role()));
alter table "public"."question_document_revisions" add column if not exists "project_key" text;
alter table "public"."question_document_revisions" add column if not exists "owner" text;
alter table "public"."question_document_revisions" add column if not exists "parties" text[];
create or replace function public.question_document_revisions_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.question_document_revisions; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.question_document_revisions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.question_document_revisions for each row execute function public.question_document_revisions_row_security_stamp();
alter table only "public"."question_document_revisions" enable row level security;
create policy dispatch_row_security on "public"."question_document_revisions" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."question_document_revisions" using (not (select public.dispatch_request_role()));
alter table "public"."question_owner_revisions" add column if not exists "project_key" text;
alter table "public"."question_owner_revisions" add column if not exists "owner" text;
alter table "public"."question_owner_revisions" add column if not exists "parties" text[];
create or replace function public.question_owner_revisions_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.question_owner_revisions; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.issues p where p.key = t.issue_key for key share;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.question_owner_revisions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.question_owner_revisions for each row execute function public.question_owner_revisions_row_security_stamp();
alter table only "public"."question_owner_revisions" enable row level security;
create policy dispatch_row_security on "public"."question_owner_revisions" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."question_owner_revisions" using (not (select public.dispatch_request_role()));
alter table "public"."question_project_revisions" add column if not exists "project_key" text;
alter table only "public"."question_project_revisions" enable row level security;
create policy dispatch_row_security on "public"."question_project_revisions" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."question_project_revisions" using (not (select public.dispatch_request_role()));
alter table "public"."question_version_revisions" add column if not exists "project_key" text;
alter table "public"."question_version_revisions" add column if not exists "owner" text;
alter table "public"."question_version_revisions" add column if not exists "parties" text[];
create or replace function public.question_version_revisions_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.question_version_revisions; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.question_version_revisions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.question_version_revisions for each row execute function public.question_version_revisions_row_security_stamp();
alter table only "public"."question_version_revisions" enable row level security;
create policy dispatch_row_security on "public"."question_version_revisions" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."question_version_revisions" using (not (select public.dispatch_request_role()));
alter table only "public"."reference_excerpt_backoff" enable row level security;
create policy dispatch_row_security on "public"."reference_excerpt_backoff" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."reference_excerpt_backoff" using (not (select public.dispatch_request_role()));
alter table "public"."reference_excerpt_freshness" add column if not exists "project_key" text;
alter table "public"."reference_excerpt_freshness" add column if not exists "owner" text;
alter table "public"."reference_excerpt_freshness" add column if not exists "parties" text[];
create or replace function public.reference_excerpt_freshness_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.reference_excerpt_freshness; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.reference_excerpt_freshness_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.reference_excerpt_freshness for each row execute function public.reference_excerpt_freshness_row_security_stamp();
alter table only "public"."reference_excerpt_freshness" enable row level security;
create policy dispatch_row_security on "public"."reference_excerpt_freshness" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."reference_excerpt_freshness" using (not (select public.dispatch_request_role()));
alter table "public"."reference_excerpt_owed" add column if not exists "project_key" text;
alter table "public"."reference_excerpt_owed" add column if not exists "owner" text;
alter table "public"."reference_excerpt_owed" add column if not exists "parties" text[];
create or replace function public.reference_excerpt_owed_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.reference_excerpt_owed; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.reference_excerpt_owed_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.reference_excerpt_owed for each row execute function public.reference_excerpt_owed_row_security_stamp();
alter table only "public"."reference_excerpt_owed" enable row level security;
create policy dispatch_row_security on "public"."reference_excerpt_owed" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."reference_excerpt_owed" using (not (select public.dispatch_request_role()));
alter table "public"."request_key_steps" add column if not exists "project_key" text;
alter table "public"."request_key_steps" add column if not exists "owner" text;
alter table "public"."request_key_steps" add column if not exists "parties" text[];
alter table "public"."request_key_steps" add column if not exists "target_project_keys" text[];
alter table "public"."request_key_steps" add column if not exists "target_owner_required" boolean;
alter table "public"."request_key_steps" add column if not exists "target_parties" text[];
alter table "public"."request_key_steps" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
create or replace function public.request_key_steps_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.request_key_steps; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.issues p where p.key = t.entry ->> 'key' for key share;
perform 1 from public.issues p where p.key = t.entry ->> 'key' for key share;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select p.project_key as project from public.issues p where p.key = t.entry ->> 'key') copied where project is not null and project <> '' order by project);
  if not (not exists (select from public.issues p where (p.key = t.entry ->> 'key') and (p.project_key is null)) and not exists (select from public.issues p where (p.key = t.entry ->> 'key') and (p.project_key is null))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.issues p where (p.key = t.entry ->> 'key') and (p.project_key is null)) and not exists (select from public.issues p where (p.key = t.entry ->> 'key') and (p.project_key is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select p.project_key as project from public.issues p where p.key = t.entry ->> 'key') source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.entry ->> 'key') homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.issues p where (p.key = t.entry ->> 'key') and (p.project_key is null)) and not exists (select from public.issues p where (p.key = t.entry ->> 'key') and (p.project_key is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties ) homes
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
revoke all on function public.request_key_steps_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.request_key_steps for each row execute function public.request_key_steps_row_security_stamp();
alter table only "public"."request_key_steps" enable row level security;
create policy dispatch_row_security on "public"."request_key_steps" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."request_key_steps" using (not (select public.dispatch_request_role()));
alter table "public"."request_keys" add column if not exists "subject_project" text;
alter table "public"."request_keys" add column if not exists "owner" text;
alter table "public"."request_keys" add column if not exists "parties" text[];
alter table "public"."request_keys" add column if not exists "target_project_keys" text[];
alter table "public"."request_keys" add column if not exists "target_owner_required" boolean;
alter table "public"."request_keys" add column if not exists "target_parties" text[];
alter table "public"."request_keys" add column if not exists "reader_person" text;
alter table "public"."request_keys" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."request_keys" add column if not exists copied_reader_people text[];
create or replace function public.request_keys_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.request_keys; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := (new.recovery is distinct from old.recovery or new.source_relation is distinct from old.source_relation or new.source_id is distinct from old.source_id); copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null; end if;
if tg_op = 'UPDATE' and new.recovery is not distinct from old.recovery and new.source_relation is not distinct from old.source_relation and new.source_id is not distinct from old.source_id and (new.subject_project is not null or new.owner is not null) then return new; end if;
t := new;
perform 1 from public.messages p where p.id::text = t.recovery ->> 'message_id' for key share;
perform 1 from public.comments p where p.id::text = t.recovery ->> 'comment_id' for key share;
perform 1 from public.broadcasts p where p.id::text = t.recovery ->> 'broadcast_id' for key share;
perform 1 from public.artifact_versions p where p.artifact_id::text = t.recovery ->> 'artifact_id' and p.number::text = t.recovery ->> 'version' for key share;
perform 1 from public.artifacts p where p.id::text = t.recovery ->> 'artifact_id' for key share;
perform 1 from public.definitions p where p.id::text = t.recovery ->> 'definition_id' for key share;
perform 1 from public.issues p where p.key = t.recovery -> 'issue' ->> 'key' or p.key = t.recovery -> 'answer' ->> 'issue' for key share;
perform 1 from public.projects p where p.key = t.recovery -> 'answer' ->> 'project' for key share;
perform 1 from public.artifacts p where t.source_relation = 'artifacts' and p.id::text = t.source_id for key share;
perform 1 from public.asks p where t.source_relation = 'asks' and p.id::text = t.source_id for key share;
perform 1 from public.broadcasts p where t.source_relation = 'broadcasts' and p.id::text = t.source_id for key share;
perform 1 from public.check_results p where t.source_relation = 'check_results' and p.id::text = t.source_id for key share;
perform 1 from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id for key share;
perform 1 from public.definitions p where t.source_relation = 'definitions' and p.id::text = t.source_id for key share;
perform 1 from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id for key share;
perform 1 from public.going_runs p where t.source_relation = 'going_runs' and p.id::text = t.source_id for key share;
perform 1 from public.handoffs p where t.source_relation = 'handoffs' and p.id::text = t.source_id for key share;
perform 1 from public.issues p where t.source_relation = 'issues' and p.key = t.source_id for key share;
perform 1 from public.messages p where t.source_relation = 'messages' and p.id::text = t.source_id for key share;
perform 1 from public.projects p where t.source_relation = 'projects' and p.key = t.source_id for key share;
perform 1 from public.messages p where p.id::text = t.recovery ->> 'message_id' for key share;
perform 1 from public.comments p where p.id::text = t.recovery ->> 'comment_id' for key share;
perform 1 from public.broadcasts p where p.id::text = t.recovery ->> 'broadcast_id' for key share;
perform 1 from public.artifact_versions p where p.artifact_id::text = t.recovery ->> 'artifact_id' and p.number::text = t.recovery ->> 'version' for key share;
perform 1 from public.artifacts p where p.id::text = t.recovery ->> 'artifact_id' for key share;
perform 1 from public.definitions p where p.id::text = t.recovery ->> 'definition_id' for key share;
perform 1 from public.issues p where p.key = t.recovery -> 'issue' ->> 'key' or p.key = t.recovery -> 'answer' ->> 'issue' for key share;
perform 1 from public.projects p where p.key = t.recovery -> 'answer' ->> 'project' for key share;
perform 1 from public.artifacts p where t.source_relation = 'artifacts' and p.id::text = t.source_id for key share;
perform 1 from public.asks p where t.source_relation = 'asks' and p.id::text = t.source_id for key share;
perform 1 from public.broadcasts p where t.source_relation = 'broadcasts' and p.id::text = t.source_id for key share;
perform 1 from public.check_results p where t.source_relation = 'check_results' and p.id::text = t.source_id for key share;
perform 1 from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id for key share;
perform 1 from public.definitions p where t.source_relation = 'definitions' and p.id::text = t.source_id for key share;
perform 1 from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id for key share;
perform 1 from public.going_runs p where t.source_relation = 'going_runs' and p.id::text = t.source_id for key share;
perform 1 from public.handoffs p where t.source_relation = 'handoffs' and p.id::text = t.source_id for key share;
perform 1 from public.issues p where t.source_relation = 'issues' and p.key = t.source_id for key share;
perform 1 from public.messages p where t.source_relation = 'messages' and p.id::text = t.source_id for key share;
perform 1 from public.projects p where t.source_relation = 'projects' and p.key = t.source_id for key share;
perform 1 from public.request_key_steps p where p.login = t.login and p.idempotency_key = t.idempotency_key for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select p.reader_person as person from public.comments p where p.id::text = t.recovery ->> 'comment_id' and p.reader_person is not null union all select p.reader_person as person from public.definitions p where p.id::text = t.recovery ->> 'definition_id' and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.source_relation = 'asks' and p.id::text = t.source_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id and p.reader_person is not null union all select p.reader_person as person from public.definitions p where t.source_relation = 'definitions' and p.id::text = t.source_id and p.reader_person is not null union all select p.reader_person as person from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id::text = t.recovery ->> 'comment_id' and p.reader_person is not null union all select p.reader_person as person from public.definitions p where p.id::text = t.recovery ->> 'definition_id' and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.source_relation = 'asks' and p.id::text = t.source_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id and p.reader_person is not null union all select p.reader_person as person from public.definitions p where t.source_relation = 'definitions' and p.id::text = t.source_id and p.reader_person is not null union all select p.reader_person as person from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id and p.reader_person is not null) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (true) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(p.target_project_keys) as project from public.messages p where p.id::text = t.recovery ->> 'message_id' union all select unnest(p.target_project_keys) as project from public.comments p where p.id::text = t.recovery ->> 'comment_id' union all select unnest(p.target_project_keys) as project from public.broadcasts p where p.id::text = t.recovery ->> 'broadcast_id' union all select unnest(p.target_project_keys) as project from public.broadcasts p where t.source_relation = 'broadcasts' and p.id::text = t.source_id union all select unnest(p.target_project_keys) as project from public.check_results p where t.source_relation = 'check_results' and p.id::text = t.source_id union all select unnest(p.target_project_keys) as project from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id union all select unnest(p.target_project_keys) as project from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id union all select unnest(p.target_project_keys) as project from public.going_runs p where t.source_relation = 'going_runs' and p.id::text = t.source_id union all select unnest(p.target_project_keys) as project from public.messages p where t.source_relation = 'messages' and p.id::text = t.source_id union all select unnest(p.target_project_keys) as project from public.request_key_steps p where p.login = t.login and p.idempotency_key = t.idempotency_key) copied where project is not null and project <> '' order by project);
  if not (not exists (select from public.messages p where (p.id::text = t.recovery ->> 'message_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (p.id::text = t.recovery ->> 'comment_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.broadcasts p where (p.id::text = t.recovery ->> 'broadcast_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.artifact_versions p where (p.artifact_id::text = t.recovery ->> 'artifact_id' and p.number::text = t.recovery ->> 'version') and (p.project_key is null and p.owner is null)) and not exists (select from public.artifacts p where (p.id::text = t.recovery ->> 'artifact_id') and (p.subject_project is null and p.owner is null)) and not exists (select from public.definitions p where (p.id::text = t.recovery ->> 'definition_id') and (p.project is null and p.owner is null)) and not exists (select from public.issues p where (p.key = t.recovery -> 'issue' ->> 'key' or p.key = t.recovery -> 'answer' ->> 'issue') and (p.project_key is null)) and not exists (select from public.projects p where (p.key = t.recovery -> 'answer' ->> 'project') and (p.key is null)) and not exists (select from public.artifacts p where (t.source_relation = 'artifacts' and p.id::text = t.source_id) and (p.subject_project is null and p.owner is null)) and not exists (select from public.asks p where (t.source_relation = 'asks' and p.id::text = t.source_id) and (p.project_key is null and p.owner is null)) and not exists (select from public.broadcasts p where (t.source_relation = 'broadcasts' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.check_results p where (t.source_relation = 'check_results' and p.id::text = t.source_id) and ((p.project_key is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (t.source_relation = 'comments' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.definitions p where (t.source_relation = 'definitions' and p.id::text = t.source_id) and (p.project is null and p.owner is null)) and not exists (select from public.going_requests p where (t.source_relation = 'going_requests' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.going_runs p where (t.source_relation = 'going_runs' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.handoffs p where (t.source_relation = 'handoffs' and p.id::text = t.source_id) and (p.project_key is null)) and not exists (select from public.issues p where (t.source_relation = 'issues' and p.key = t.source_id) and (p.project_key is null)) and not exists (select from public.messages p where (t.source_relation = 'messages' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.projects p where (t.source_relation = 'projects' and p.key = t.source_id) and (p.key is null)) and not exists (select from public.messages p where (p.id::text = t.recovery ->> 'message_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (p.id::text = t.recovery ->> 'comment_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.broadcasts p where (p.id::text = t.recovery ->> 'broadcast_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.artifact_versions p where (p.artifact_id::text = t.recovery ->> 'artifact_id' and p.number::text = t.recovery ->> 'version') and (p.project_key is null and p.owner is null)) and not exists (select from public.artifacts p where (p.id::text = t.recovery ->> 'artifact_id') and (p.subject_project is null and p.owner is null)) and not exists (select from public.definitions p where (p.id::text = t.recovery ->> 'definition_id') and (p.project is null and p.owner is null)) and not exists (select from public.issues p where (p.key = t.recovery -> 'issue' ->> 'key' or p.key = t.recovery -> 'answer' ->> 'issue') and (p.project_key is null)) and not exists (select from public.projects p where (p.key = t.recovery -> 'answer' ->> 'project') and (p.key is null)) and not exists (select from public.artifacts p where (t.source_relation = 'artifacts' and p.id::text = t.source_id) and (p.subject_project is null and p.owner is null)) and not exists (select from public.asks p where (t.source_relation = 'asks' and p.id::text = t.source_id) and (p.project_key is null and p.owner is null)) and not exists (select from public.broadcasts p where (t.source_relation = 'broadcasts' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.check_results p where (t.source_relation = 'check_results' and p.id::text = t.source_id) and ((p.project_key is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (t.source_relation = 'comments' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.definitions p where (t.source_relation = 'definitions' and p.id::text = t.source_id) and (p.project is null and p.owner is null)) and not exists (select from public.going_requests p where (t.source_relation = 'going_requests' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.going_runs p where (t.source_relation = 'going_runs' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.handoffs p where (t.source_relation = 'handoffs' and p.id::text = t.source_id) and (p.project_key is null)) and not exists (select from public.issues p where (t.source_relation = 'issues' and p.key = t.source_id) and (p.project_key is null)) and not exists (select from public.messages p where (t.source_relation = 'messages' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.projects p where (t.source_relation = 'projects' and p.key = t.source_id) and (p.key is null)) and not exists (select from public.request_key_steps p where (p.login = t.login and p.idempotency_key = t.idempotency_key) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (true) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.messages p where p.id::text = t.recovery ->> 'message_id' and p.target_owner_required union all select p.target_parties as parties from public.comments p where p.id::text = t.recovery ->> 'comment_id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id::text = t.recovery ->> 'comment_id' and p.reader_person is not null union all select p.target_parties as parties from public.broadcasts p where p.id::text = t.recovery ->> 'broadcast_id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.definitions p where p.id::text = t.recovery ->> 'definition_id' and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.source_relation = 'asks' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.broadcasts p where t.source_relation = 'broadcasts' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.check_results p where t.source_relation = 'check_results' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.definitions p where t.source_relation = 'definitions' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.going_runs p where t.source_relation = 'going_runs' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.messages p where t.source_relation = 'messages' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.request_key_steps p where p.login = t.login and p.idempotency_key = t.idempotency_key and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.messages p where p.id::text = t.recovery ->> 'message_id' and p.target_owner_required union all select p.target_parties as parties from public.comments p where p.id::text = t.recovery ->> 'comment_id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id::text = t.recovery ->> 'comment_id' and p.reader_person is not null union all select p.target_parties as parties from public.broadcasts p where p.id::text = t.recovery ->> 'broadcast_id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.definitions p where p.id::text = t.recovery ->> 'definition_id' and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.source_relation = 'asks' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.broadcasts p where t.source_relation = 'broadcasts' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.check_results p where t.source_relation = 'check_results' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.definitions p where t.source_relation = 'definitions' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.going_runs p where t.source_relation = 'going_runs' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.messages p where t.source_relation = 'messages' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.request_key_steps p where p.login = t.login and p.idempotency_key = t.idempotency_key and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select p.target_parties as parties from public.messages p where p.id::text = t.recovery ->> 'message_id' and p.target_owner_required union all select p.target_parties as parties from public.comments p where p.id::text = t.recovery ->> 'comment_id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id::text = t.recovery ->> 'comment_id' and p.reader_person is not null union all select p.target_parties as parties from public.broadcasts p where p.id::text = t.recovery ->> 'broadcast_id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.definitions p where p.id::text = t.recovery ->> 'definition_id' and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.source_relation = 'asks' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.broadcasts p where t.source_relation = 'broadcasts' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.check_results p where t.source_relation = 'check_results' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.definitions p where t.source_relation = 'definitions' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.going_runs p where t.source_relation = 'going_runs' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.messages p where t.source_relation = 'messages' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.request_key_steps p where p.login = t.login and p.idempotency_key = t.idempotency_key and p.target_owner_required union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.messages p where (p.id::text = t.recovery ->> 'message_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (p.id::text = t.recovery ->> 'comment_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.broadcasts p where (p.id::text = t.recovery ->> 'broadcast_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.artifact_versions p where (p.artifact_id::text = t.recovery ->> 'artifact_id' and p.number::text = t.recovery ->> 'version') and (p.project_key is null and p.owner is null)) and not exists (select from public.artifacts p where (p.id::text = t.recovery ->> 'artifact_id') and (p.subject_project is null and p.owner is null)) and not exists (select from public.definitions p where (p.id::text = t.recovery ->> 'definition_id') and (p.project is null and p.owner is null)) and not exists (select from public.issues p where (p.key = t.recovery -> 'issue' ->> 'key' or p.key = t.recovery -> 'answer' ->> 'issue') and (p.project_key is null)) and not exists (select from public.projects p where (p.key = t.recovery -> 'answer' ->> 'project') and (p.key is null)) and not exists (select from public.artifacts p where (t.source_relation = 'artifacts' and p.id::text = t.source_id) and (p.subject_project is null and p.owner is null)) and not exists (select from public.asks p where (t.source_relation = 'asks' and p.id::text = t.source_id) and (p.project_key is null and p.owner is null)) and not exists (select from public.broadcasts p where (t.source_relation = 'broadcasts' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.check_results p where (t.source_relation = 'check_results' and p.id::text = t.source_id) and ((p.project_key is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (t.source_relation = 'comments' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.definitions p where (t.source_relation = 'definitions' and p.id::text = t.source_id) and (p.project is null and p.owner is null)) and not exists (select from public.going_requests p where (t.source_relation = 'going_requests' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.going_runs p where (t.source_relation = 'going_runs' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.handoffs p where (t.source_relation = 'handoffs' and p.id::text = t.source_id) and (p.project_key is null)) and not exists (select from public.issues p where (t.source_relation = 'issues' and p.key = t.source_id) and (p.project_key is null)) and not exists (select from public.messages p where (t.source_relation = 'messages' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.projects p where (t.source_relation = 'projects' and p.key = t.source_id) and (p.key is null)) and not exists (select from public.messages p where (p.id::text = t.recovery ->> 'message_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (p.id::text = t.recovery ->> 'comment_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.broadcasts p where (p.id::text = t.recovery ->> 'broadcast_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.artifact_versions p where (p.artifact_id::text = t.recovery ->> 'artifact_id' and p.number::text = t.recovery ->> 'version') and (p.project_key is null and p.owner is null)) and not exists (select from public.artifacts p where (p.id::text = t.recovery ->> 'artifact_id') and (p.subject_project is null and p.owner is null)) and not exists (select from public.definitions p where (p.id::text = t.recovery ->> 'definition_id') and (p.project is null and p.owner is null)) and not exists (select from public.issues p where (p.key = t.recovery -> 'issue' ->> 'key' or p.key = t.recovery -> 'answer' ->> 'issue') and (p.project_key is null)) and not exists (select from public.projects p where (p.key = t.recovery -> 'answer' ->> 'project') and (p.key is null)) and not exists (select from public.artifacts p where (t.source_relation = 'artifacts' and p.id::text = t.source_id) and (p.subject_project is null and p.owner is null)) and not exists (select from public.asks p where (t.source_relation = 'asks' and p.id::text = t.source_id) and (p.project_key is null and p.owner is null)) and not exists (select from public.broadcasts p where (t.source_relation = 'broadcasts' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.check_results p where (t.source_relation = 'check_results' and p.id::text = t.source_id) and ((p.project_key is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (t.source_relation = 'comments' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.definitions p where (t.source_relation = 'definitions' and p.id::text = t.source_id) and (p.project is null and p.owner is null)) and not exists (select from public.going_requests p where (t.source_relation = 'going_requests' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.going_runs p where (t.source_relation = 'going_runs' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.handoffs p where (t.source_relation = 'handoffs' and p.id::text = t.source_id) and (p.project_key is null)) and not exists (select from public.issues p where (t.source_relation = 'issues' and p.key = t.source_id) and (p.project_key is null)) and not exists (select from public.messages p where (t.source_relation = 'messages' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.projects p where (t.source_relation = 'projects' and p.key = t.source_id) and (p.key is null)) and not exists (select from public.request_key_steps p where (p.login = t.login and p.idempotency_key = t.idempotency_key) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(p.target_project_keys) as project from public.messages p where p.id::text = t.recovery ->> 'message_id' union all select unnest(p.target_project_keys) as project from public.comments p where p.id::text = t.recovery ->> 'comment_id' union all select unnest(p.target_project_keys) as project from public.broadcasts p where p.id::text = t.recovery ->> 'broadcast_id' union all select unnest(p.target_project_keys) as project from public.broadcasts p where t.source_relation = 'broadcasts' and p.id::text = t.source_id union all select unnest(p.target_project_keys) as project from public.check_results p where t.source_relation = 'check_results' and p.id::text = t.source_id union all select unnest(p.target_project_keys) as project from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id union all select unnest(p.target_project_keys) as project from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id union all select unnest(p.target_project_keys) as project from public.going_runs p where t.source_relation = 'going_runs' and p.id::text = t.source_id union all select unnest(p.target_project_keys) as project from public.messages p where t.source_relation = 'messages' and p.id::text = t.source_id union all select unnest(p.target_project_keys) as project from public.request_key_steps p where p.login = t.login and p.idempotency_key = t.idempotency_key) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.messages p where p.id::text = t.recovery ->> 'message_id' and p.target_owner_required union all select p.target_parties as parties from public.comments p where p.id::text = t.recovery ->> 'comment_id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id::text = t.recovery ->> 'comment_id' and p.reader_person is not null union all select p.target_parties as parties from public.broadcasts p where p.id::text = t.recovery ->> 'broadcast_id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.definitions p where p.id::text = t.recovery ->> 'definition_id' and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.source_relation = 'asks' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.broadcasts p where t.source_relation = 'broadcasts' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.check_results p where t.source_relation = 'check_results' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.definitions p where t.source_relation = 'definitions' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.going_runs p where t.source_relation = 'going_runs' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.messages p where t.source_relation = 'messages' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.request_key_steps p where p.login = t.login and p.idempotency_key = t.idempotency_key and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.messages p where p.id::text = t.recovery ->> 'message_id' and p.target_owner_required union all select p.target_parties as parties from public.comments p where p.id::text = t.recovery ->> 'comment_id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id::text = t.recovery ->> 'comment_id' and p.reader_person is not null union all select p.target_parties as parties from public.broadcasts p where p.id::text = t.recovery ->> 'broadcast_id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.definitions p where p.id::text = t.recovery ->> 'definition_id' and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.source_relation = 'asks' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.broadcasts p where t.source_relation = 'broadcasts' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.check_results p where t.source_relation = 'check_results' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.definitions p where t.source_relation = 'definitions' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.going_runs p where t.source_relation = 'going_runs' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.messages p where t.source_relation = 'messages' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.request_key_steps p where p.login = t.login and p.idempotency_key = t.idempotency_key and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select p.target_parties as parties from public.messages p where p.id::text = t.recovery ->> 'message_id' and p.target_owner_required union all select p.target_parties as parties from public.comments p where p.id::text = t.recovery ->> 'comment_id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where p.id::text = t.recovery ->> 'comment_id' and p.reader_person is not null union all select p.target_parties as parties from public.broadcasts p where p.id::text = t.recovery ->> 'broadcast_id' and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.definitions p where p.id::text = t.recovery ->> 'definition_id' and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.source_relation = 'asks' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.broadcasts p where t.source_relation = 'broadcasts' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.check_results p where t.source_relation = 'check_results' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.definitions p where t.source_relation = 'definitions' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id and p.reader_person is not null union all select p.target_parties as parties from public.going_runs p where t.source_relation = 'going_runs' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.messages p where t.source_relation = 'messages' and p.id::text = t.source_id and p.target_owner_required union all select p.target_parties as parties from public.request_key_steps p where p.login = t.login and p.idempotency_key = t.idempotency_key and p.target_owner_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person union all select person from (select p.reader_person as person from public.comments p where p.id::text = t.recovery ->> 'comment_id' and p.reader_person is not null union all select p.reader_person as person from public.definitions p where p.id::text = t.recovery ->> 'definition_id' and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.source_relation = 'asks' and p.id::text = t.source_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id and p.reader_person is not null union all select p.reader_person as person from public.definitions p where t.source_relation = 'definitions' and p.id::text = t.source_id and p.reader_person is not null union all select p.reader_person as person from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where p.id::text = t.recovery ->> 'comment_id' and p.reader_person is not null union all select p.reader_person as person from public.definitions p where p.id::text = t.recovery ->> 'definition_id' and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.source_relation = 'asks' and p.id::text = t.source_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id and p.reader_person is not null union all select p.reader_person as person from public.definitions p where t.source_relation = 'definitions' and p.id::text = t.source_id and p.reader_person is not null union all select p.reader_person as person from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id and p.reader_person is not null) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where p.id::text = t.recovery ->> 'message_id' union all select 1 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where p.id::text = t.recovery ->> 'comment_id' union all select 2 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.broadcasts p where p.id::text = t.recovery ->> 'broadcast_id' union all select 3 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifact_versions p where p.artifact_id::text = t.recovery ->> 'artifact_id' and p.number::text = t.recovery ->> 'version' union all select 4 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id::text = t.recovery ->> 'artifact_id' union all select 5 as place, (p.project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.definitions p where p.id::text = t.recovery ->> 'definition_id' union all select 6 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.recovery -> 'issue' ->> 'key' or p.key = t.recovery -> 'answer' ->> 'issue' union all select 7 as place, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.projects p where p.key = t.recovery -> 'answer' ->> 'project' union all select 8 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where t.source_relation = 'artifacts' and p.id::text = t.source_id union all select 9 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where t.source_relation = 'asks' and p.id::text = t.source_id union all select 10 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.broadcasts p where t.source_relation = 'broadcasts' and p.id::text = t.source_id union all select 11 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.check_results p where t.source_relation = 'check_results' and p.id::text = t.source_id union all select 12 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where t.source_relation = 'comments' and p.id::text = t.source_id union all select 13 as place, (p.project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.definitions p where t.source_relation = 'definitions' and p.id::text = t.source_id union all select 14 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.going_requests p where t.source_relation = 'going_requests' and p.id::text = t.source_id union all select 15 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.going_runs p where t.source_relation = 'going_runs' and p.id::text = t.source_id union all select 16 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.handoffs p where t.source_relation = 'handoffs' and p.id::text = t.source_id union all select 17 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where t.source_relation = 'issues' and p.key = t.source_id union all select 18 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where t.source_relation = 'messages' and p.id::text = t.source_id union all select 19 as place, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.projects p where t.source_relation = 'projects' and p.key = t.source_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not exists (select from public.messages p where (p.id::text = t.recovery ->> 'message_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (p.id::text = t.recovery ->> 'comment_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.broadcasts p where (p.id::text = t.recovery ->> 'broadcast_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.artifact_versions p where (p.artifact_id::text = t.recovery ->> 'artifact_id' and p.number::text = t.recovery ->> 'version') and (p.project_key is null and p.owner is null)) and not exists (select from public.artifacts p where (p.id::text = t.recovery ->> 'artifact_id') and (p.subject_project is null and p.owner is null)) and not exists (select from public.definitions p where (p.id::text = t.recovery ->> 'definition_id') and (p.project is null and p.owner is null)) and not exists (select from public.issues p where (p.key = t.recovery -> 'issue' ->> 'key' or p.key = t.recovery -> 'answer' ->> 'issue') and (p.project_key is null)) and not exists (select from public.projects p where (p.key = t.recovery -> 'answer' ->> 'project') and (p.key is null)) and not exists (select from public.artifacts p where (t.source_relation = 'artifacts' and p.id::text = t.source_id) and (p.subject_project is null and p.owner is null)) and not exists (select from public.asks p where (t.source_relation = 'asks' and p.id::text = t.source_id) and (p.project_key is null and p.owner is null)) and not exists (select from public.broadcasts p where (t.source_relation = 'broadcasts' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.check_results p where (t.source_relation = 'check_results' and p.id::text = t.source_id) and ((p.project_key is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (t.source_relation = 'comments' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.definitions p where (t.source_relation = 'definitions' and p.id::text = t.source_id) and (p.project is null and p.owner is null)) and not exists (select from public.going_requests p where (t.source_relation = 'going_requests' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.going_runs p where (t.source_relation = 'going_runs' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.handoffs p where (t.source_relation = 'handoffs' and p.id::text = t.source_id) and (p.project_key is null)) and not exists (select from public.issues p where (t.source_relation = 'issues' and p.key = t.source_id) and (p.project_key is null)) and not exists (select from public.messages p where (t.source_relation = 'messages' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.projects p where (t.source_relation = 'projects' and p.key = t.source_id) and (p.key is null)) and not exists (select from public.messages p where (p.id::text = t.recovery ->> 'message_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (p.id::text = t.recovery ->> 'comment_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.broadcasts p where (p.id::text = t.recovery ->> 'broadcast_id') and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.artifact_versions p where (p.artifact_id::text = t.recovery ->> 'artifact_id' and p.number::text = t.recovery ->> 'version') and (p.project_key is null and p.owner is null)) and not exists (select from public.artifacts p where (p.id::text = t.recovery ->> 'artifact_id') and (p.subject_project is null and p.owner is null)) and not exists (select from public.definitions p where (p.id::text = t.recovery ->> 'definition_id') and (p.project is null and p.owner is null)) and not exists (select from public.issues p where (p.key = t.recovery -> 'issue' ->> 'key' or p.key = t.recovery -> 'answer' ->> 'issue') and (p.project_key is null)) and not exists (select from public.projects p where (p.key = t.recovery -> 'answer' ->> 'project') and (p.key is null)) and not exists (select from public.artifacts p where (t.source_relation = 'artifacts' and p.id::text = t.source_id) and (p.subject_project is null and p.owner is null)) and not exists (select from public.asks p where (t.source_relation = 'asks' and p.id::text = t.source_id) and (p.project_key is null and p.owner is null)) and not exists (select from public.broadcasts p where (t.source_relation = 'broadcasts' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.check_results p where (t.source_relation = 'check_results' and p.id::text = t.source_id) and ((p.project_key is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (t.source_relation = 'comments' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.definitions p where (t.source_relation = 'definitions' and p.id::text = t.source_id) and (p.project is null and p.owner is null)) and not exists (select from public.going_requests p where (t.source_relation = 'going_requests' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.going_runs p where (t.source_relation = 'going_runs' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.handoffs p where (t.source_relation = 'handoffs' and p.id::text = t.source_id) and (p.project_key is null)) and not exists (select from public.issues p where (t.source_relation = 'issues' and p.key = t.source_id) and (p.project_key is null)) and not exists (select from public.messages p where (t.source_relation = 'messages' and p.id::text = t.source_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.projects p where (t.source_relation = 'projects' and p.key = t.source_id) and (p.key is null)) and not exists (select from public.request_key_steps p where (p.login = t.login and p.idempotency_key = t.idempotency_key) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)))) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 1 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 2 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 3 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 4 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 5 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 6 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 7 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 8 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 9 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 10 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 11 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 12 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 13 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 14 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 15 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 16 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 17 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 18 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 19 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.request_keys_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.request_keys for each row execute function public.request_keys_row_security_stamp();
alter table only "public"."request_keys" enable row level security;
create policy dispatch_row_security on "public"."request_keys" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."request_keys" using (not (select public.dispatch_request_role()));
alter table "public"."route_roster" add column if not exists "project_key" text;
alter table "public"."route_roster" add column if not exists "owner" text;
alter table "public"."route_roster" add column if not exists "parties" text[];
create or replace function public.route_roster_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.route_roster; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.route_roster_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.route_roster for each row execute function public.route_roster_row_security_stamp();
alter table only "public"."route_roster" enable row level security;
create policy dispatch_row_security on "public"."route_roster" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."route_roster" using (not (select public.dispatch_request_role()));
alter table only "public"."search_coverage_counts" enable row level security;
create policy dispatch_row_security on "public"."search_coverage_counts" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_coverage_counts" using (not (select public.dispatch_request_role()));
alter table only "public"."search_coverage_deltas" enable row level security;
create policy dispatch_row_security on "public"."search_coverage_deltas" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_coverage_deltas" using (not (select public.dispatch_request_role()));
alter table only "public"."search_coverage_filled" enable row level security;
create policy dispatch_row_security on "public"."search_coverage_filled" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_coverage_filled" using (not (select public.dispatch_request_role()));
alter table "public"."search_coverage_issues" add column if not exists "project_key" text;
create or replace function public.search_coverage_issues_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.search_coverage_issues; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
perform 1 from public.issues p where p.key = t.key for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.search_coverage_issues_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.search_coverage_issues for each row execute function public.search_coverage_issues_row_security_stamp();
alter table only "public"."search_coverage_issues" enable row level security;
create policy dispatch_row_security on "public"."search_coverage_issues" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."search_coverage_issues" using (not (select public.dispatch_request_role()));
alter table "public"."search_items" add column if not exists "subject_project" text;
alter table "public"."search_items" add column if not exists "owner" text;
alter table "public"."search_items" add column if not exists "parties" text[];
alter table "public"."search_items" add column if not exists "target_project_keys" text[];
alter table "public"."search_items" add column if not exists "target_owner_required" boolean;
alter table "public"."search_items" add column if not exists "target_parties" text[];
alter table "public"."search_items" add column if not exists "reader_person" text;
alter table "public"."search_items" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."search_items" add column if not exists copied_reader_people text[];
create or replace function public.search_items_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.search_items; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.issues p where t.kind = 'issue' and p.key = t.id for key share;
perform 1 from public.artifacts p where t.kind = 'document' and p.id::text = t.id for key share;
perform 1 from public.comments p where t.kind = 'comment' and p.id::text = t.id for key share;
perform 1 from public.asks p where t.kind = 'ask' and p.id::text = t.id for key share;
perform 1 from public.messages p where t.kind = 'message' and p.id::text = t.id for key share;
perform 1 from public.issues p where t.kind = 'issue' and p.key = t.id for key share;
perform 1 from public.artifacts p where t.kind = 'document' and p.id::text = t.id for key share;
perform 1 from public.comments p where t.kind = 'comment' and p.id::text = t.id for key share;
perform 1 from public.asks p where t.kind = 'ask' and p.id::text = t.id for key share;
perform 1 from public.messages p where t.kind = 'message' and p.id::text = t.id for key share;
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
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.issues p where (t.kind = 'issue' and p.key = t.id) and (p.project_key is null)) and not exists (select from public.artifacts p where (t.kind = 'document' and p.id::text = t.id) and (p.subject_project is null and p.owner is null)) and not exists (select from public.comments p where (t.kind = 'comment' and p.id::text = t.id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.asks p where (t.kind = 'ask' and p.id::text = t.id) and (p.project_key is null and p.owner is null)) and not exists (select from public.messages p where (t.kind = 'message' and p.id::text = t.id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where t.kind = 'comment' and p.id::text = t.id union all select unnest(p.target_project_keys) as project from public.messages p where t.kind = 'message' and p.id::text = t.id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where t.kind = 'comment' and p.id::text = t.id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment' and p.id::text = t.id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask' and p.id::text = t.id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message' and p.id::text = t.id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where t.kind = 'comment' and p.id::text = t.id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment' and p.id::text = t.id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask' and p.id::text = t.id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message' and p.id::text = t.id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where t.kind = 'comment' and p.id::text = t.id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment' and p.id::text = t.id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask' and p.id::text = t.id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message' and p.id::text = t.id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where t.kind = 'comment' and p.id::text = t.id and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.kind = 'ask' and p.id::text = t.id and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.kind = 'comment' and p.id::text = t.id and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.kind = 'ask' and p.id::text = t.id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where t.kind = 'issue' and p.key = t.id union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where t.kind = 'document' and p.id::text = t.id union all select 2 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where t.kind = 'comment' and p.id::text = t.id union all select 3 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where t.kind = 'ask' and p.id::text = t.id union all select 4 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where t.kind = 'message' and p.id::text = t.id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.issues p where (t.kind = 'issue' and p.key = t.id) and (p.project_key is null)) and not exists (select from public.artifacts p where (t.kind = 'document' and p.id::text = t.id) and (p.subject_project is null and p.owner is null)) and not exists (select from public.comments p where (t.kind = 'comment' and p.id::text = t.id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.asks p where (t.kind = 'ask' and p.id::text = t.id) and (p.project_key is null and p.owner is null)) and not exists (select from public.messages p where (t.kind = 'message' and p.id::text = t.id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.comments p where t.kind = 'comment' and p.id::text = t.id union all select unnest(p.target_project_keys) as project from public.messages p where t.kind = 'message' and p.id::text = t.id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.comments p where t.kind = 'comment' and p.id::text = t.id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment' and p.id::text = t.id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask' and p.id::text = t.id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message' and p.id::text = t.id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.comments p where t.kind = 'comment' and p.id::text = t.id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment' and p.id::text = t.id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask' and p.id::text = t.id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message' and p.id::text = t.id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.comments p where t.kind = 'comment' and p.id::text = t.id and p.target_owner_required union all select array['person:' || p.reader_person] as parties from public.comments p where t.kind = 'comment' and p.id::text = t.id and p.reader_person is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.kind = 'ask' and p.id::text = t.id and p.reader_person is not null union all select p.target_parties as parties from public.messages p where t.kind = 'message' and p.id::text = t.id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where t.kind = 'comment' and p.id::text = t.id and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.kind = 'ask' and p.id::text = t.id and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.kind = 'comment' and p.id::text = t.id and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.kind = 'ask' and p.id::text = t.id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where t.kind = 'issue' and p.key = t.id union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where t.kind = 'document' and p.id::text = t.id union all select 2 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where t.kind = 'comment' and p.id::text = t.id union all select 3 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where t.kind = 'ask' and p.id::text = t.id union all select 4 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where t.kind = 'message' and p.id::text = t.id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.search_items_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.search_items for each row execute function public.search_items_row_security_stamp();
alter table only "public"."search_items" enable row level security;
create policy dispatch_row_security on "public"."search_items" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_items" using (not (select public.dispatch_request_role()));
create or replace function public.dispatch_search_items_policy() returns text language sql immutable set search_path = pg_catalog, public, pg_temp as $policy$ select '(("s"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("s"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("s"."owner" is not null and "s"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("s"."reader_person" is null or (''person:'' || "s"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("s"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("s"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "s"."target_owner_required" or ((select public.dispatch_viewer_open())) or "s"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("s"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))'::text $policy$;
revoke all on function public.dispatch_search_items_policy() from public;
grant execute on function public.dispatch_search_items_policy() to dispatch_app;
alter table only "public"."search_items_bm25_terms" enable row level security;
create policy dispatch_row_security on "public"."search_items_bm25_terms" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_items_bm25_terms" using (not (select public.dispatch_request_role()));
alter table only "public"."search_items_bm25_terms_fill" enable row level security;
create policy dispatch_row_security on "public"."search_items_bm25_terms_fill" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_items_bm25_terms_fill" using (not (select public.dispatch_request_role()));
alter table only "public"."search_items_fill" enable row level security;
create policy dispatch_row_security on "public"."search_items_fill" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_items_fill" using (not (select public.dispatch_request_role()));
alter table only "public"."search_items_queue" enable row level security;
create policy dispatch_row_security on "public"."search_items_queue" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_items_queue" using (not (select public.dispatch_request_role()));
alter table "public"."search_term_queue" add column if not exists "project_key" text;
alter table "public"."search_term_queue" add column if not exists "owner" text;
alter table "public"."search_term_queue" add column if not exists "parties" text[];
alter table "public"."search_term_queue" add column if not exists "reader_person" text;
alter table "public"."search_term_queue" add column if not exists copied_reader_people text[];
create or replace function public.search_term_queue_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.search_term_queue; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.comments p where t.kind = 'comment' and p.id = t.item_id for key share;
perform 1 from public.asks p where t.kind = 'ask' and p.id = t.item_id for key share;
perform 1 from public.messages p where t.kind = 'message' and p.id = t.item_id for key share;
perform 1 from public.issues p where p.key = t.issue_key for key share;
perform 1 from public.artifacts p where p.id = t.artifact_id for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where t.kind = 'comment' and p.id = t.item_id and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.kind = 'ask' and p.id = t.item_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where t.kind = 'comment' and p.id = t.item_id union all select 1 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where t.kind = 'ask' and p.id = t.item_id union all select 2 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where t.kind = 'message' and p.id = t.item_id union all select 3 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key union all select 4 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.comments p where t.kind = 'comment' and p.id = t.item_id and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.kind = 'ask' and p.id = t.item_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where t.kind = 'comment' and p.id = t.item_id union all select 1 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where t.kind = 'ask' and p.id = t.item_id union all select 2 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where t.kind = 'message' and p.id = t.item_id union all select 3 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key union all select 4 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.artifact_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.search_term_queue_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.search_term_queue for each row execute function public.search_term_queue_row_security_stamp();
alter table only "public"."search_term_queue" enable row level security;
create policy dispatch_row_security on "public"."search_term_queue" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[])))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))));
create policy dispatch_other_roles on "public"."search_term_queue" using (not (select public.dispatch_request_role()));
alter table "public"."search_term_stats" add column if not exists "project_key" text;
alter table only "public"."search_term_stats" enable row level security;
create policy dispatch_row_security on "public"."search_term_stats" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."search_term_stats" using (not (select public.dispatch_request_role()));
alter table "public"."search_term_totals" add column if not exists "project_key" text;
alter table only "public"."search_term_totals" enable row level security;
create policy dispatch_row_security on "public"."search_term_totals" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."search_term_totals" using (not (select public.dispatch_request_role()));
alter table "public"."search_text_versions" add column if not exists "project_key" text;
alter table only "public"."search_text_versions" enable row level security;
create policy dispatch_row_security on "public"."search_text_versions" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."search_text_versions" using (not (select public.dispatch_request_role()));
alter table "public"."search_text_versions_spec" add column if not exists "project_key" text;
create or replace function public.search_text_versions_spec_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.search_text_versions_spec; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
perform 1 from public.issues p where p.key = t.id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.search_text_versions_spec_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.search_text_versions_spec for each row execute function public.search_text_versions_spec_row_security_stamp();
alter table only "public"."search_text_versions_spec" enable row level security;
create policy dispatch_row_security on "public"."search_text_versions_spec" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."search_text_versions_spec" using (not (select public.dispatch_request_role()));
alter table only "public"."server_process_excerpts_owed_by_document" enable row level security;
create policy dispatch_row_security on "public"."server_process_excerpts_owed_by_document" to dispatch_app using (true) with check (true);
create policy dispatch_other_roles on "public"."server_process_excerpts_owed_by_document" using (not (select public.dispatch_request_role()));
alter table "public"."session_owners" add column if not exists "project_key" text;
alter table "public"."session_owners" add column if not exists "owner" text;
alter table "public"."session_owners" add column if not exists "parties" text[];
create or replace function public.session_owners_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.session_owners; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
perform 1 from public.agent_sessions p where p.id = t.session_id for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.agent_sessions p where p.id = t.session_id union all select 1 as place, (null::text)::text as project, ('session:' || t.session_id)::text as owner, (array(select distinct person from unnest(array[('session:' || t.session_id)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.agent_sessions p where p.id = t.session_id union all select 1 as place, (null::text)::text as project, ('session:' || t.session_id)::text as owner, (array(select distinct person from unnest(array[('session:' || t.session_id)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.session_owners_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.session_owners for each row execute function public.session_owners_row_security_stamp();
alter table only "public"."session_owners" enable row level security;
create policy dispatch_row_security on "public"."session_owners" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."session_owners" using (not (select public.dispatch_request_role()));
alter table "public"."session_titles" add column if not exists "project_key" text;
alter table "public"."session_titles" add column if not exists "owner" text;
alter table "public"."session_titles" add column if not exists "parties" text[];
alter table "public"."session_titles" add column if not exists writer_project text, add column if not exists writer_person text, add column if not exists writer_recorded boolean, add column if not exists writer_decides boolean, add column if not exists writer_project_known boolean, add column if not exists writer_origin text, add column if not exists recipient_project text;
create or replace function public.session_titles_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.session_titles; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := (new.title is distinct from old.title or new.titled_at is distinct from old.titled_at or new.writer_actor is distinct from old.writer_actor); copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
if tg_op = 'INSERT' or replacing then
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.writer_actor)->>'project';
    new.writer_person := case when (t.writer_actor)->>'kind' = 'user' then (t.writer_actor)->>'id' end;
    new.writer_recorded := false;
  end if;
end if;
t := new;
select * into writer from public.dispatch_writer_keys((t.writer_actor)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), ('session:' || t.session_id)::text, (null::text)::text);
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := writer.writer_project;
  new.writer_project_known := writer.writer_project_known;
  new.recipient_project := writer.recipient_project;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from public.dispatch_writer_keys((t.writer_actor)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), ('session:' || t.session_id)::text, (null::text)::text) writer union all select 1 as place, (null::text)::text as project, ('session:' || t.session_id)::text as owner, (array(select distinct person from unnest(array[('session:' || t.session_id)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 1 as place, (null::text)::text as project, ('session:' || t.session_id)::text as owner, (array(select distinct person from unnest(array[('session:' || t.session_id)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
return new;
end
$$;
revoke all on function public.session_titles_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.session_titles for each row execute function public.session_titles_row_security_stamp();
alter table only "public"."session_titles" enable row level security;
create policy dispatch_row_security on "public"."session_titles" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."session_titles" using (not (select public.dispatch_request_role()));
alter table only "public"."session_titles_backfill" enable row level security;
create policy dispatch_row_security on "public"."session_titles_backfill" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."session_titles_backfill" using (not (select public.dispatch_request_role()));
alter table "public"."spec_check_results" add column if not exists "project_key" text;
alter table only "public"."spec_check_results" enable row level security;
create policy dispatch_row_security on "public"."spec_check_results" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."spec_check_results" using (not (select public.dispatch_request_role()));
alter table "public"."spec_check_run_reads" add column if not exists "project_key" text;
alter table only "public"."spec_check_run_reads" enable row level security;
create policy dispatch_row_security on "public"."spec_check_run_reads" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."spec_check_run_reads" using (not (select public.dispatch_request_role()));
alter table "public"."user_agent_pin" add column if not exists "project_key" text;
alter table "public"."user_agent_pin" add column if not exists "owner" text;
alter table "public"."user_agent_pin" add column if not exists "parties" text[];
create or replace function public.user_agent_pin_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.user_agent_pin; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (null::text)::text as project, ('person:' || t.login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.login)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (null::text)::text as project, ('person:' || t.login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.login)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.user_agent_pin_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.user_agent_pin for each row execute function public.user_agent_pin_row_security_stamp();
alter table only "public"."user_agent_pin" enable row level security;
create policy dispatch_row_security on "public"."user_agent_pin" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."user_agent_pin" using (not (select public.dispatch_request_role()));
alter table "public"."user_agent_read" add column if not exists "project_key" text;
alter table "public"."user_agent_read" add column if not exists "owner" text;
alter table "public"."user_agent_read" add column if not exists "parties" text[];
create or replace function public.user_agent_read_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.user_agent_read; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (null::text)::text as project, ('person:' || t.login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.login)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (null::text)::text as project, ('person:' || t.login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.login)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.user_agent_read_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.user_agent_read for each row execute function public.user_agent_read_row_security_stamp();
alter table only "public"."user_agent_read" enable row level security;
create policy dispatch_row_security on "public"."user_agent_read" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."user_agent_read" using (not (select public.dispatch_request_role()));
alter table "public"."user_agent_reply_read" add column if not exists "project_key" text;
alter table "public"."user_agent_reply_read" add column if not exists "owner" text;
alter table "public"."user_agent_reply_read" add column if not exists "parties" text[];
create or replace function public.user_agent_reply_read_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.user_agent_reply_read; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (null::text)::text as project, ('person:' || t.login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.login)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (null::text)::text as project, ('person:' || t.login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.login)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.user_agent_reply_read_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.user_agent_reply_read for each row execute function public.user_agent_reply_read_row_security_stamp();
alter table only "public"."user_agent_reply_read" enable row level security;
create policy dispatch_row_security on "public"."user_agent_reply_read" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."user_agent_reply_read" using (not (select public.dispatch_request_role()));
alter table "public"."user_agent_state" add column if not exists "project_key" text;
alter table "public"."user_agent_state" add column if not exists "owner" text;
alter table "public"."user_agent_state" add column if not exists "parties" text[];
create or replace function public.user_agent_state_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.user_agent_state; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (null::text)::text as project, ('person:' || t.login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.login)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (null::text)::text as project, ('person:' || t.login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.login)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.user_agent_state_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.user_agent_state for each row execute function public.user_agent_state_row_security_stamp();
alter table only "public"."user_agent_state" enable row level security;
create policy dispatch_row_security on "public"."user_agent_state" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."user_agent_state" using (not (select public.dispatch_request_role()));
alter table "public"."user_agent_thread_dismissed" add column if not exists "project_key" text;
alter table "public"."user_agent_thread_dismissed" add column if not exists "owner" text;
alter table "public"."user_agent_thread_dismissed" add column if not exists "parties" text[];
alter table "public"."user_agent_thread_dismissed" add column if not exists "target_project_keys" text[];
alter table "public"."user_agent_thread_dismissed" add column if not exists "target_owner_required" boolean;
alter table "public"."user_agent_thread_dismissed" add column if not exists "target_parties" text[];
alter table "public"."user_agent_thread_dismissed" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
create or replace function public.user_agent_thread_dismissed_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.user_agent_thread_dismissed; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.messages p where p.id = t.message_id for key share;
perform 1 from public.messages p where p.id = t.message_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.messages p where p.id = t.message_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where p.id = t.message_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.messages p where (p.id = t.message_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select unnest(p.target_project_keys) as project from public.messages p where p.id = t.message_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from public.messages p where p.id = t.message_id and p.target_owner_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where p.id = t.message_id) homes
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
revoke all on function public.user_agent_thread_dismissed_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.user_agent_thread_dismissed for each row execute function public.user_agent_thread_dismissed_row_security_stamp();
alter table only "public"."user_agent_thread_dismissed" enable row level security;
create policy dispatch_row_security on "public"."user_agent_thread_dismissed" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."user_agent_thread_dismissed" using (not (select public.dispatch_request_role()));
alter table "public"."user_ask_snooze" add column if not exists "project_key" text;
alter table "public"."user_ask_snooze" add column if not exists "owner" text;
alter table "public"."user_ask_snooze" add column if not exists "parties" text[];
alter table "public"."user_ask_snooze" add column if not exists "target_project_keys" text[];
alter table "public"."user_ask_snooze" add column if not exists "target_owner_required" boolean;
alter table "public"."user_ask_snooze" add column if not exists "target_parties" text[];
alter table "public"."user_ask_snooze" add column if not exists "reader_person" text;
alter table "public"."user_ask_snooze" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."user_ask_snooze" add column if not exists copied_reader_people text[];
create or replace function public.user_ask_snooze_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.user_ask_snooze; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
perform 1 from public.asks p where p.id = t.ask_id for key share;
perform 1 from public.asks p where p.id = t.ask_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.asks p where (p.id = t.ask_id) and (p.project_key is null and p.owner is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select array['person:' || p.reader_person] as parties from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.asks p where (p.id = t.ask_id) and (p.project_key is null and p.owner is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select array['person:' || p.reader_person] as parties from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select p.reader_person as person from public.asks p where p.id = t.ask_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.ask_id) homes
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
revoke all on function public.user_ask_snooze_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.user_ask_snooze for each row execute function public.user_ask_snooze_row_security_stamp();
alter table only "public"."user_ask_snooze" enable row level security;
create policy dispatch_row_security on "public"."user_ask_snooze" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."user_ask_snooze" using (not (select public.dispatch_request_role()));
alter table "public"."user_document_reads" add column if not exists "project_key" text;
alter table "public"."user_document_reads" add column if not exists "owner" text;
alter table "public"."user_document_reads" add column if not exists "parties" text[];
alter table "public"."user_document_reads" add column if not exists writer_project text, add column if not exists writer_person text, add column if not exists writer_recorded boolean, add column if not exists writer_decides boolean, add column if not exists writer_project_known boolean, add column if not exists writer_origin text, add column if not exists recipient_project text;
create or replace function public.user_document_reads_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.user_document_reads; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
if tg_op = 'INSERT' or replacing then
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (jsonb_build_object('kind', 'user', 'id', t.login))->>'project';
    new.writer_person := case when (jsonb_build_object('kind', 'user', 'id', t.login))->>'kind' = 'user' then (jsonb_build_object('kind', 'user', 'id', t.login))->>'id' end;
    new.writer_recorded := false;
  end if;
end if;
t := new;
select * into writer from public.dispatch_writer_keys((jsonb_build_object('kind', 'user', 'id', t.login))::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), ('person:' || t.login)::text, (null::text)::text);
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := writer.writer_project;
  new.writer_project_known := writer.writer_project_known;
  new.recipient_project := writer.recipient_project;
end if;
t := new;
perform 1 from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.subject_project is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.subject_project is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from public.dispatch_writer_keys((jsonb_build_object('kind', 'user', 'id', t.login))::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), ('person:' || t.login)::text, (null::text)::text) writer union all select 2 as place, (null::text)::text as project, ('person:' || t.login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.login)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties, (case when p.subject_project is null and p.owner is null then null::boolean else false end)::boolean as writer_decides, (case when p.subject_project is null and p.owner is null then 'unknown' else 'parent' end)::text as writer_origin from public.artifacts p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (null::text)::text as project, ('person:' || t.login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.login)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
return new;
end
$$;
revoke all on function public.user_document_reads_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.user_document_reads for each row execute function public.user_document_reads_row_security_stamp();
alter table only "public"."user_document_reads" enable row level security;
create policy dispatch_row_security on "public"."user_document_reads" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."user_document_reads" using (not (select public.dispatch_request_role()));
alter table "public"."user_issue_state" add column if not exists "project_key" text;
create or replace function public.user_issue_state_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.user_issue_state; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
perform 1 from public.issues p where p.key = t.issue_key for key share;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.issue_key) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.user_issue_state_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.user_issue_state for each row execute function public.user_issue_state_row_security_stamp();
alter table only "public"."user_issue_state" enable row level security;
create policy dispatch_row_security on "public"."user_issue_state" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."user_issue_state" using (not (select public.dispatch_request_role()));
alter table "public"."user_threads" add column if not exists "subject_project" text;
alter table "public"."user_threads" add column if not exists "owner" text;
alter table "public"."user_threads" add column if not exists "parties" text[];
alter table "public"."user_threads" add column if not exists "reader_person" text;
alter table "public"."user_threads" add column if not exists copied_reader_people text[];
create or replace function public.user_threads_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.user_threads; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.subject_project is null and old.owner is null; end if;
t := new;
perform 1 from public.asks p where t.kind = 'ask' and p.id = t.thread_id for key share;
perform 1 from public.comments p where t.kind = 'comment' and p.id = t.thread_id for key share;
perform 1 from public.messages p where t.kind = 'message' and p.id = t.thread_id for key share;
perform 1 from public.projects p where p.key = t.project_key for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where t.kind = 'ask' and p.id = t.thread_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.kind = 'comment' and p.id = t.thread_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where t.kind = 'ask' and p.id = t.thread_id union all select 1 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where t.kind = 'comment' and p.id = t.thread_id union all select 2 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where t.kind = 'message' and p.id = t.thread_id union all select 3 as place, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.projects p where p.key = t.project_key union all select 4 as place, (null::text)::text as project, ('person:' || t.login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.login)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where t.kind = 'ask' and p.id = t.thread_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.kind = 'comment' and p.id = t.thread_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where t.kind = 'ask' and p.id = t.thread_id union all select 1 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.comments p where t.kind = 'comment' and p.id = t.thread_id union all select 2 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.messages p where t.kind = 'message' and p.id = t.thread_id union all select 3 as place, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.projects p where p.key = t.project_key union all select 4 as place, (null::text)::text as project, ('person:' || t.login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.login)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.user_threads_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.user_threads for each row execute function public.user_threads_row_security_stamp();
alter table only "public"."user_threads" enable row level security;
create policy dispatch_row_security on "public"."user_threads" to dispatch_app using ((("subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("subject_project" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[])))) with check ((("subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("subject_project" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))));
create policy dispatch_other_roles on "public"."user_threads" using (not (select public.dispatch_request_role()));
alter table "public"."word_questions" add column if not exists "project" text;
alter table "public"."word_questions" add column if not exists "owner" text;
alter table "public"."word_questions" add column if not exists "parties" text[];
alter table "public"."word_questions" add column if not exists "reader_person" text;
alter table "public"."word_questions" add column if not exists copied_reader_people text[];
create or replace function public.word_questions_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.word_questions; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project is null and old.owner is null; end if;
t := new;
perform 1 from public.definitions p where t.source = 'define' and 'define:' || p.id::text = t.text_key for key share;
perform 1 from public.events p where t.source = 'event' and p.id = t.event_id for key share;
perform 1 from public.projects p where p.key = t.project for key share;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.definitions p where t.source = 'define' and 'define:' || p.id::text = t.text_key and p.reader_person is not null union all select p.reader_person as person from public.events p where t.source = 'event' and p.id = t.event_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.definitions p where t.source = 'define' and 'define:' || p.id::text = t.text_key union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.events p where t.source = 'event' and p.id = t.event_id union all select 2 as place, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.projects p where p.key = t.project union all select 3 as place, (null::text)::text as project, (case when t.person is null then 'deployment' else 'person:' || t.person end)::text as owner, (array(select distinct person from unnest(array[(case when t.person is null then 'deployment' else 'person:' || t.person end)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.definitions p where t.source = 'define' and 'define:' || p.id::text = t.text_key and p.reader_person is not null union all select p.reader_person as person from public.events p where t.source = 'event' and p.id = t.event_id and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.definitions p where t.source = 'define' and 'define:' || p.id::text = t.text_key union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.events p where t.source = 'event' and p.id = t.event_id union all select 2 as place, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.projects p where p.key = t.project union all select 3 as place, (null::text)::text as project, (case when t.person is null then 'deployment' else 'person:' || t.person end)::text as owner, (array(select distinct person from unnest(array[(case when t.person is null then 'deployment' else 'person:' || t.person end)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project := k.key_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.reader_person := k.key_reader_person;
return new;
end
$$;
revoke all on function public.word_questions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.word_questions for each row execute function public.word_questions_row_security_stamp();
alter table only "public"."word_questions" enable row level security;
create policy dispatch_row_security on "public"."word_questions" to dispatch_app using ((("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[])))) with check ((("project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))));
create policy dispatch_other_roles on "public"."word_questions" using (not (select public.dispatch_request_role()));
alter table "public"."write_suggestions" add column if not exists "project_key" text;
alter table "public"."write_suggestions" add column if not exists "owner" text;
alter table "public"."write_suggestions" add column if not exists "parties" text[];
alter table "public"."write_suggestions" add column if not exists "target_project_keys" text[];
alter table "public"."write_suggestions" add column if not exists "target_owner_required" boolean;
alter table "public"."write_suggestions" add column if not exists "target_parties" text[];
alter table "public"."write_suggestions" add column if not exists "reader_person" text;
alter table "public"."write_suggestions" add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];
alter table "public"."write_suggestions" add column if not exists copied_reader_people text[];
create or replace function public.write_suggestions_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.write_suggestions; k record; writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;
begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing) and (t.source_issue_key is not null) and not exists (select from public.issues p where p.key = t.source_issue_key) then
  raise exception 'the named parent of write_suggestions is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.issues p where p.key = t.source_issue_key for key share;
if (tg_op = 'INSERT' or replacing) and (t.source_artifact_id is not null) and not exists (select from public.artifacts p where p.id = t.source_artifact_id) then
  raise exception 'the named parent of write_suggestions is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.artifacts p where p.id = t.source_artifact_id for key share;
if (tg_op = 'INSERT' or replacing) and (t.source_ask_id is not null) and not exists (select from public.asks p where p.id = t.source_ask_id) then
  raise exception 'the named parent of write_suggestions is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.asks p where p.id = t.source_ask_id for key share;
if (tg_op = 'INSERT' or replacing) and (t.suggested_issue_key is not null) and not exists (select from public.issues p where p.key = t.suggested_issue_key) then
  raise exception 'the named parent of write_suggestions is missing' using errcode = 'foreign_key_violation';
end if;
perform 1 from public.issues p where p.key = t.suggested_issue_key for key share;
perform 1 from public.projects p where p.key = t.suggested_project_key for key share;
perform 1 from public.issues p where t.suggested_kind = 'issue' and p.key = t.suggested_id for key share;
perform 1 from public.artifacts p where t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id) for key share;
perform 1 from public.artifacts p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1) for key share;
perform 1 from public.comments p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id for key share;
perform 1 from public.comments p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) for key share;
perform 1 from public.asks p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id for key share;
perform 1 from public.asks p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) for key share;
perform 1 from public.messages p where t.suggested_kind = 'message' and p.id::text = t.suggested_id for key share;
perform 1 from public.messages p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) for key share;
perform 1 from public.check_results p where t.suggested_kind = 'result' and p.id::text = t.suggested_id for key share;
perform 1 from public.components p where t.suggested_kind = 'component' and p.project_key || '/' || p.id = t.suggested_id for key share;
perform 1 from public.handoffs p where t.suggested_kind = 'handoff' and p.id::text = t.suggested_id for key share;
perform 1 from public.projects p where t.suggested_kind = 'project' and p.key = t.suggested_id for key share;
perform 1 from public.agent_sessions p where t.suggested_kind = 'session' and p.id = t.suggested_id for key share;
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
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.issues p where (p.key = t.suggested_issue_key) and (p.project_key is null)) and not exists (select from public.projects p where (p.key = t.suggested_project_key) and (p.key is null)) and not exists (select from public.issues p where (t.suggested_kind = 'issue' and p.key = t.suggested_id) and (p.project_key is null)) and not exists (select from public.artifacts p where (t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id)) and (p.subject_project is null and p.owner is null)) and not exists (select from public.artifacts p where (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1)) and (p.subject_project is null and p.owner is null)) and not exists (select from public.comments p where (t.suggested_kind = 'comment' and p.id::text = t.suggested_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.asks p where (t.suggested_kind = 'ask' and p.id::text = t.suggested_id) and (p.project_key is null and p.owner is null)) and not exists (select from public.asks p where (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) and (p.project_key is null and p.owner is null)) and not exists (select from public.messages p where (t.suggested_kind = 'message' and p.id::text = t.suggested_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.check_results p where (t.suggested_kind = 'result' and p.id::text = t.suggested_id) and ((p.project_key is null) or p.target_project_keys is null)) and not exists (select from public.components p where (t.suggested_kind = 'component' and p.project_key || '/' || p.id = t.suggested_id) and (p.project_key is null)) and not exists (select from public.handoffs p where (t.suggested_kind = 'handoff' and p.id::text = t.suggested_id) and (p.project_key is null)) and not exists (select from public.projects p where (t.suggested_kind = 'project' and p.key = t.suggested_id) and (p.key is null)) and not exists (select from public.agent_sessions p where (t.suggested_kind = 'session' and p.id = t.suggested_id) and (p.project_key is null and p.owner is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select p.project_key as project from public.issues p where p.key = t.suggested_issue_key union all select p.key as project from public.projects p where p.key = t.suggested_project_key union all select p.project_key as project from public.issues p where t.suggested_kind = 'issue' and p.key = t.suggested_id union all select p.subject_project as project from public.artifacts p where t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id) union all select p.subject_project as project from public.artifacts p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1) union all select p.project_key as project from public.comments p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id union all select p.project_key as project from public.comments p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) union all select p.project_key as project from public.asks p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id union all select p.project_key as project from public.asks p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) union all select p.project_key as project from public.messages p where t.suggested_kind = 'message' and p.id::text = t.suggested_id union all select p.project_key as project from public.messages p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) union all select p.project_key as project from public.check_results p where t.suggested_kind = 'result' and p.id::text = t.suggested_id union all select p.project_key as project from public.components p where t.suggested_kind = 'component' and p.project_key || '/' || p.id = t.suggested_id union all select p.project_key as project from public.handoffs p where t.suggested_kind = 'handoff' and p.id::text = t.suggested_id union all select p.key as project from public.projects p where t.suggested_kind = 'project' and p.key = t.suggested_id union all select p.project_key as project from public.agent_sessions p where t.suggested_kind = 'session' and p.id = t.suggested_id union all select unnest(t.copied_project_keys) as project union all select project from (select null::text as project where false) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.parties as parties from public.artifacts p where t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id) and p.subject_project is null and p.owner is not null union all select p.parties as parties from public.artifacts p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1) and p.subject_project is null and p.owner is not null union all select p.parties as parties from public.comments p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id and p.reader_person is not null union all select p.parties as parties from public.comments p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.reader_person is not null union all select p.parties as parties from public.asks p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id and p.reader_person is not null union all select p.parties as parties from public.asks p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.reader_person is not null union all select p.parties as parties from public.messages p where t.suggested_kind = 'message' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select p.parties as parties from public.messages p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select p.parties as parties from public.agent_sessions p where t.suggested_kind = 'session' and p.id = t.suggested_id and p.project_key is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from public.artifacts p where t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id) and p.subject_project is null and p.owner is not null union all select p.parties as parties from public.artifacts p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1) and p.subject_project is null and p.owner is not null union all select p.parties as parties from public.comments p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id and p.reader_person is not null union all select p.parties as parties from public.comments p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.reader_person is not null union all select p.parties as parties from public.asks p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id and p.reader_person is not null union all select p.parties as parties from public.asks p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.reader_person is not null union all select p.parties as parties from public.messages p where t.suggested_kind = 'message' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select p.parties as parties from public.messages p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select p.parties as parties from public.agent_sessions p where t.suggested_kind = 'session' and p.id = t.suggested_id and p.project_key is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select p.parties as parties from public.artifacts p where t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id) and p.subject_project is null and p.owner is not null union all select p.parties as parties from public.artifacts p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1) and p.subject_project is null and p.owner is not null union all select p.parties as parties from public.comments p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id and p.reader_person is not null union all select p.parties as parties from public.comments p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.reader_person is not null union all select p.parties as parties from public.asks p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id and p.reader_person is not null union all select p.parties as parties from public.asks p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.reader_person is not null union all select p.parties as parties from public.messages p where t.suggested_kind = 'message' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select p.parties as parties from public.messages p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select p.parties as parties from public.agent_sessions p where t.suggested_kind = 'session' and p.id = t.suggested_id and p.project_key is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select null::text[] as parties where false) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.source_ask_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.reader_person is not null union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.source_issue_key union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.source_artifact_id union all select 2 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.source_ask_id) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not exists (select from public.issues p where (p.key = t.suggested_issue_key) and (p.project_key is null)) and not exists (select from public.projects p where (p.key = t.suggested_project_key) and (p.key is null)) and not exists (select from public.issues p where (t.suggested_kind = 'issue' and p.key = t.suggested_id) and (p.project_key is null)) and not exists (select from public.artifacts p where (t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id)) and (p.subject_project is null and p.owner is null)) and not exists (select from public.artifacts p where (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1)) and (p.subject_project is null and p.owner is null)) and not exists (select from public.comments p where (t.suggested_kind = 'comment' and p.id::text = t.suggested_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.comments p where (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.asks p where (t.suggested_kind = 'ask' and p.id::text = t.suggested_id) and (p.project_key is null and p.owner is null)) and not exists (select from public.asks p where (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) and (p.project_key is null and p.owner is null)) and not exists (select from public.messages p where (t.suggested_kind = 'message' and p.id::text = t.suggested_id) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.messages p where (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) and ((p.project_key is null and p.owner is null) or p.target_project_keys is null)) and not exists (select from public.check_results p where (t.suggested_kind = 'result' and p.id::text = t.suggested_id) and ((p.project_key is null) or p.target_project_keys is null)) and not exists (select from public.components p where (t.suggested_kind = 'component' and p.project_key || '/' || p.id = t.suggested_id) and (p.project_key is null)) and not exists (select from public.handoffs p where (t.suggested_kind = 'handoff' and p.id::text = t.suggested_id) and (p.project_key is null)) and not exists (select from public.projects p where (t.suggested_kind = 'project' and p.key = t.suggested_id) and (p.key is null)) and not exists (select from public.agent_sessions p where (t.suggested_kind = 'session' and p.id = t.suggested_id) and (p.project_key is null and p.owner is null))) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select p.project_key as project from public.issues p where p.key = t.suggested_issue_key union all select p.key as project from public.projects p where p.key = t.suggested_project_key union all select p.project_key as project from public.issues p where t.suggested_kind = 'issue' and p.key = t.suggested_id union all select p.subject_project as project from public.artifacts p where t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id) union all select p.subject_project as project from public.artifacts p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1) union all select p.project_key as project from public.comments p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id union all select p.project_key as project from public.comments p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) union all select p.project_key as project from public.asks p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id union all select p.project_key as project from public.asks p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) union all select p.project_key as project from public.messages p where t.suggested_kind = 'message' and p.id::text = t.suggested_id union all select p.project_key as project from public.messages p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) union all select p.project_key as project from public.check_results p where t.suggested_kind = 'result' and p.id::text = t.suggested_id union all select p.project_key as project from public.components p where t.suggested_kind = 'component' and p.project_key || '/' || p.id = t.suggested_id union all select p.project_key as project from public.handoffs p where t.suggested_kind = 'handoff' and p.id::text = t.suggested_id union all select p.key as project from public.projects p where t.suggested_kind = 'project' and p.key = t.suggested_id union all select p.project_key as project from public.agent_sessions p where t.suggested_kind = 'session' and p.id = t.suggested_id union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select p.parties as parties from public.artifacts p where t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id) and p.subject_project is null and p.owner is not null union all select p.parties as parties from public.artifacts p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1) and p.subject_project is null and p.owner is not null union all select p.parties as parties from public.comments p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id and p.reader_person is not null union all select p.parties as parties from public.comments p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.reader_person is not null union all select p.parties as parties from public.asks p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id and p.reader_person is not null union all select p.parties as parties from public.asks p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.reader_person is not null union all select p.parties as parties from public.messages p where t.suggested_kind = 'message' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select p.parties as parties from public.messages p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select p.parties as parties from public.agent_sessions p where t.suggested_kind = 'session' and p.id = t.suggested_id and p.project_key is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from public.artifacts p where t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id) and p.subject_project is null and p.owner is not null union all select p.parties as parties from public.artifacts p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1) and p.subject_project is null and p.owner is not null union all select p.parties as parties from public.comments p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id and p.reader_person is not null union all select p.parties as parties from public.comments p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.reader_person is not null union all select p.parties as parties from public.asks p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id and p.reader_person is not null union all select p.parties as parties from public.asks p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.reader_person is not null union all select p.parties as parties from public.messages p where t.suggested_kind = 'message' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select p.parties as parties from public.messages p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select p.parties as parties from public.agent_sessions p where t.suggested_kind = 'session' and p.id = t.suggested_id and p.project_key is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select p.parties as parties from public.artifacts p where t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id) and p.subject_project is null and p.owner is not null union all select p.parties as parties from public.artifacts p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1) and p.subject_project is null and p.owner is not null union all select p.parties as parties from public.comments p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id and p.reader_person is not null union all select p.parties as parties from public.comments p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.comments p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.reader_person is not null union all select p.parties as parties from public.asks p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id and p.reader_person is not null union all select p.parties as parties from public.asks p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select array['person:' || p.reader_person] as parties from public.asks p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.reader_person is not null union all select p.parties as parties from public.messages p where t.suggested_kind = 'message' and p.id::text = t.suggested_id and p.project_key is null and p.owner is not null union all select p.parties as parties from public.messages p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.project_key is null and p.owner is not null union all select p.parties as parties from public.agent_sessions p where t.suggested_kind = 'session' and p.id = t.suggested_id and p.project_key is null and p.owner is not null union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select p.reader_person as person from public.asks p where p.id = t.source_ask_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id and p.reader_person is not null union all select p.reader_person as person from public.comments p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id and p.reader_person is not null union all select p.reader_person as person from public.asks p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and p.reader_person is not null union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from public.issues p where p.key = t.source_issue_key union all select 1 as place, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.artifacts p where p.id = t.source_artifact_id union all select 2 as place, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from public.asks p where p.id = t.source_ask_id) homes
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
create or replace trigger zz_row_security_stamp before insert or update on public.write_suggestions for each row execute function public.write_suggestions_row_security_stamp();
alter table only "public"."write_suggestions" enable row level security;
create policy dispatch_row_security on "public"."write_suggestions" to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."write_suggestions" using (not (select public.dispatch_request_role()));
create or replace function public.agent_sessions_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.project_key is distinct from new.project_key or old.owner is distinct from new.owner or old.parties is distinct from new.parties) then return null; end if;
  perform 1 from public.agent_sessions held where held.ctid = new.ctid for update;
update public.podview_metric_cache t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.session_id;
update public.session_owners t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.session_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'session' and p.id = t.suggested_id;
end if;

return null;
end
$$;
revoke all on function public.agent_sessions_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.agent_sessions for each row execute function public.agent_sessions_row_security_propagate();
create or replace function public.artifact_versions_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then
update public.artifacts t set "subject_project" = t."subject_project" from (select (new).*) p where p.artifact_id = t.id and p.number = (select max(newest.number) from public.artifact_versions newest where newest.artifact_id = t.id);
else
  if not (old.project_key is distinct from new.project_key or old.owner is distinct from new.owner or old.parties is distinct from new.parties) then return null; end if;
  perform 1 from public.artifact_versions held where held.ctid = new.ctid for update;
update public.artifact_version_forms t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.version_id;
update public.artifacts t set "subject_project" = t."subject_project" from (select (new).*) p where p.artifact_id = t.id and p.number = (select max(newest.number) from public.artifact_versions newest where newest.artifact_id = t.id);
end if;

return null;
end
$$;
revoke all on function public.artifact_versions_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.artifact_versions for each row execute function public.artifact_versions_row_security_propagate();
create or replace function public.artifacts_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.subject_project is distinct from new.subject_project or old.owner is distinct from new.owner or old.parties is distinct from new.parties) then return null; end if;
  perform 1 from public.artifacts held where held.ctid = new.ctid for update;
update public.artifact_deletions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.artifact_retirements t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.artifact_reviews t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.artifact_version_counts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.artifact_versions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.asks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.check_results t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
update public.check_state_sets t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
update public.check_states t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
update public.comment_watermarks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.comments t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.decision_keeps t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.definitions t set "project" = t."project" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.doc_ask_block_authors t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.doc_closed_edit_sources t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.doc_conditional_edit_queue t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.doc_guarded_ranges t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.doc_pending_authors t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.doc_refused_clients t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.doc_retired_clients t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.document_block_versions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.document_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.document_edit_notices t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.document_search t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1);
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1);
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1);
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1);
update public.file_text t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.question_document_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.question_owner_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.question_version_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.reference_excerpt_freshness t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.reference_excerpt_owed t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'document' and p.id::text = t.id;
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'document' and p.id::text = t.id;
update public.search_term_queue t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.user_document_reads t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.source_artifact_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id);
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1);
end if;

return null;
end
$$;
revoke all on function public.artifacts_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.artifacts for each row execute function public.artifacts_row_security_propagate();
create or replace function public.asks_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.project_key is distinct from new.project_key or old.owner is distinct from new.owner or old.parties is distinct from new.parties or old.reader_person is distinct from new.reader_person) then return null; end if;
  perform 1 from public.asks held where held.ctid = new.ctid for update;
update public.answer_agreements t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.ask_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.ask_block_texts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.ask_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.ask_followers t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.ask_rewrites t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.definitions t set "project" = t."project" from (select (new).*) p where p.id = t.ask_id;
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.push_waits t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
update public.search_term_queue t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask' and p.id = t.item_id;
update public.user_ask_snooze t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.user_ask_snooze t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id = t.thread_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.source_ask_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2);
end if;

return null;
end
$$;
revoke all on function public.asks_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.asks for each row execute function public.asks_row_security_propagate();
create or replace function public.check_results_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.project_key is distinct from new.project_key or old.target_project_keys is distinct from new.target_project_keys or old.target_owner_required is distinct from new.target_owner_required or old.target_parties is distinct from new.target_parties) then return null; end if;
  perform 1 from public.check_results held where held.ctid = new.ctid for update;
update public.check_result_retractions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.result_id;
update public.check_result_retractions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.result_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'result' and p.id::text = t.suggested_id;
end if;

return null;
end
$$;
revoke all on function public.check_results_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.check_results for each row execute function public.check_results_row_security_propagate();
create or replace function public.comments_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.project_key is distinct from new.project_key or old.owner is distinct from new.owner or old.parties is distinct from new.parties or old.target_project_keys is distinct from new.target_project_keys or old.target_owner_required is distinct from new.target_owner_required or old.target_parties is distinct from new.target_parties or old.reader_person is distinct from new.reader_person) then return null; end if;
  perform 1 from public.comments held where held.ctid = new.ctid for update;
update public.comment_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_block_texts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_block_texts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_fallback_copies t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_fallback_copies t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_list_marks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_list_marks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_thread_follows t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_thread_follows t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind = 'comment' and p.id = t.post_id;
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind = 'comment' and p.id = t.post_id;
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.id;
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.id;
update public.search_term_queue t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment' and p.id = t.item_id;
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id = t.thread_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2);
end if;

return null;
end
$$;
revoke all on function public.comments_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.comments for each row execute function public.comments_row_security_propagate();
create or replace function public.components_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.project_key is distinct from new.project_key) then return null; end if;
  perform 1 from public.components held where held.ctid = new.ctid for update;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'component' and p.project_key || '/' || p.id = t.suggested_id;
end if;

return null;
end
$$;
revoke all on function public.components_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.components for each row execute function public.components_row_security_propagate();
create or replace function public.definitions_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.project is distinct from new.project or old.owner is distinct from new.owner or old.parties is distinct from new.parties or old.reader_person is distinct from new.reader_person) then return null; end if;
  perform 1 from public.definitions held where held.ctid = new.ctid for update;
update public.word_questions t set "project" = t."project" from (select (new).*) p where t.source = 'define' and 'define:' || p.id::text = t.text_key;
end if;

return null;
end
$$;
revoke all on function public.definitions_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.definitions for each row execute function public.definitions_row_security_propagate();
create or replace function public.events_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.subject_project is distinct from new.subject_project or old.owner is distinct from new.owner or old.parties is distinct from new.parties or old.target_project_keys is distinct from new.target_project_keys or old.target_owner_required is distinct from new.target_owner_required or old.target_parties is distinct from new.target_parties or old.reader_person is distinct from new.reader_person) then return null; end if;
  perform 1 from public.events held where held.ctid = new.ctid for update;
update public.outbox_role_copy_expiries t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.event_id;
update public.outbox_role_copy_expiries t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.event_id;
update public.project_access_changes t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.event_id;
update public.word_questions t set "project" = t."project" from (select (new).*) p where t.source = 'event' and p.id = t.event_id;
end if;

return null;
end
$$;
revoke all on function public.events_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.events for each row execute function public.events_row_security_propagate();
create or replace function public.going_plans_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.project_key is distinct from new.project_key or old.owner is distinct from new.owner or old.parties is distinct from new.parties or old.target_project_keys is distinct from new.target_project_keys or old.target_owner_required is distinct from new.target_owner_required or old.target_parties is distinct from new.target_parties) then return null; end if;
  perform 1 from public.going_plans held where held.ctid = new.ctid for update;
update public.going_plan_rows t set "project_key" = t."project_key" from (select (new).*) p where p.run_id = t.run_id and p.plan = t.plan;
update public.going_plan_rows t set "project_key" = t."project_key" from (select (new).*) p where p.run_id = t.run_id and p.plan = t.plan;
end if;

return null;
end
$$;
revoke all on function public.going_plans_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.going_plans for each row execute function public.going_plans_row_security_propagate();
create or replace function public.going_request_posts_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.project_key is distinct from new.project_key or old.owner is distinct from new.owner or old.parties is distinct from new.parties or old.target_project_keys is distinct from new.target_project_keys or old.target_owner_required is distinct from new.target_owner_required or old.target_parties is distinct from new.target_parties or old.reader_person is distinct from new.reader_person or to_jsonb(old) is distinct from to_jsonb(new)) then return null; end if;
  perform 1 from public.going_request_posts held where held.ctid = new.ctid for update;

end if;
update public.going_requests p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.request_id;
return null;
end
$$;
revoke all on function public.going_request_posts_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.going_request_posts for each row execute function public.going_request_posts_row_security_propagate();
create or replace function public.going_requests_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.project_key is distinct from new.project_key or old.owner is distinct from new.owner or old.parties is distinct from new.parties or old.target_project_keys is distinct from new.target_project_keys or old.target_owner_required is distinct from new.target_owner_required or old.target_parties is distinct from new.target_parties or old.reader_person is distinct from new.reader_person) then return null; end if;
  perform 1 from public.going_requests held where held.ctid = new.ctid for update;
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.request_id;
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.request_id;
update public.going_request_posts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.request_id;
end if;

return null;
end
$$;
revoke all on function public.going_requests_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.going_requests for each row execute function public.going_requests_row_security_propagate();
create or replace function public.going_runs_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.project_key is distinct from new.project_key or old.owner is distinct from new.owner or old.parties is distinct from new.parties or old.target_project_keys is distinct from new.target_project_keys or old.target_owner_required is distinct from new.target_owner_required or old.target_parties is distinct from new.target_parties) then return null; end if;
  perform 1 from public.going_runs held where held.ctid = new.ctid for update;
update public.going_plans t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.run_id;
update public.going_plans t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.run_id;
update public.going_run_events t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.run_id;
update public.going_run_events t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.run_id;
update public.going_run_steps t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.run_id;
update public.going_run_steps t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.run_id;
end if;

return null;
end
$$;
revoke all on function public.going_runs_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.going_runs for each row execute function public.going_runs_row_security_propagate();
create or replace function public.graph_nodes_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.subject_project is distinct from new.subject_project or old.owner is distinct from new.owner or old.subject_parties is distinct from new.subject_parties or old.target_project_keys is distinct from new.target_project_keys or old.target_owner_required is distinct from new.target_owner_required or old.target_parties is distinct from new.target_parties or old.reader_person is distinct from new.reader_person) then return null; end if;
  perform 1 from public.graph_nodes held where held.ctid = new.ctid for update;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end and p.id = t.suggested_id;
end if;

return null;
end
$$;
revoke all on function public.graph_nodes_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.graph_nodes for each row execute function public.graph_nodes_row_security_propagate();
create or replace function public.handoffs_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.project_key is distinct from new.project_key) then return null; end if;
  perform 1 from public.handoffs held where held.ctid = new.ctid for update;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'handoff' and p.id::text = t.suggested_id;
end if;

return null;
end
$$;
revoke all on function public.handoffs_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.handoffs for each row execute function public.handoffs_row_security_propagate();
create or replace function public.issues_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.project_key is distinct from new.project_key) then return null; end if;
  perform 1 from public.issues held where held.ctid = new.ctid for update;
update public.asks t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.check_results t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.check_results t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.check_issue_key;
update public.check_state_serials t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.check_state_sets t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.check_states t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.comment_watermarks t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.comments t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.design_gate_changes t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue;
update public.design_gate_publications t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue;
update public.design_gates t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue;
update public.embedding_issue_sources t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.key;
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'issue' and p.key = t.owner_key;
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'issue' and p.key = t.owner_key;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'issue' and p.key = t.id;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'issue' and p.key = t.id;
update public.event_write_ids t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.going_runs t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.context ->> 'issue' and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.project_key = any(public.dispatch_viewer_projects()));
update public.handoffs t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.issue_component_members t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.issue_components t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.messages t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.priority_members t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.question_owner_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.search_coverage_issues t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.key;
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'issue' and p.key = t.id;
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'issue' and p.key = t.id;
update public.search_term_queue t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.search_text_versions_spec t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.id;
update public.user_issue_state t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.source_issue_key;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.suggested_issue_key;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'issue' and p.key = t.suggested_id;
end if;

return null;
end
$$;
revoke all on function public.issues_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.issues for each row execute function public.issues_row_security_propagate();
create or replace function public.messages_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.project_key is distinct from new.project_key or old.owner is distinct from new.owner or old.parties is distinct from new.parties or old.target_project_keys is distinct from new.target_project_keys or old.target_owner_required is distinct from new.target_owner_required or old.target_parties is distinct from new.target_parties or to_jsonb(old) is distinct from to_jsonb(new)) then return null; end if;
  perform 1 from public.messages held where held.ctid = new.ctid for update;
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id;
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id;
update public.message_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
update public.message_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
update public.message_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
update public.message_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
update public.message_send_request_keys t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
update public.message_send_request_keys t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id::text = t.id;
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id::text = t.id;
update public.search_term_queue t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message' and p.id = t.item_id;
update public.user_agent_thread_dismissed t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
update public.user_agent_thread_dismissed t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id = t.thread_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'message' and p.id::text = t.suggested_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2);
end if;
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
return null;
end
$$;
revoke all on function public.messages_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.messages for each row execute function public.messages_row_security_propagate();
create or replace function public.projects_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.key is distinct from new.key) then return null; end if;
  perform 1 from public.projects held where held.ctid = new.ctid for update;
update public.artifacts t set "subject_project" = t."subject_project" from (select (new).*) p where p.key = t.project_key;
update public.going_requests t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.project and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.key = any(public.dispatch_viewer_projects()));
update public.going_runs t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.context ->> 'project' and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.key = any(public.dispatch_viewer_projects()));
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where p.key = t.project_key;
update public.word_questions t set "project" = t."project" from (select (new).*) p where p.key = t.project;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.suggested_project_key;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'project' and p.key = t.suggested_id;
end if;

return null;
end
$$;
revoke all on function public.projects_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.projects for each row execute function public.projects_row_security_propagate();
create or replace function public.request_key_steps_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (old.project_key is distinct from new.project_key or old.owner is distinct from new.owner or old.parties is distinct from new.parties or old.target_project_keys is distinct from new.target_project_keys or old.target_owner_required is distinct from new.target_owner_required or old.target_parties is distinct from new.target_parties or to_jsonb(old) is distinct from to_jsonb(new)) then return null; end if;
  perform 1 from public.request_key_steps held where held.ctid = new.ctid for update;

end if;
update public.request_keys p set "subject_project" = p."subject_project" from (select (new).*) t where p.login = t.login and p.idempotency_key = t.idempotency_key;
return null;
end
$$;
revoke all on function public.request_key_steps_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.request_key_steps for each row execute function public.request_key_steps_row_security_propagate();
